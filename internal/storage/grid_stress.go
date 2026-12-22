package storage

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// Unified grid, phase 3 (grid rule 3): day stress. The heart rate of awake
// hours without a workout (plus 30 minutes) and without movement (< 1000 steps)
// against the personal resting norm of such hours, per wall hour and per day.
// Every rule is a dbt macro (grid_hour_hr_estimate_v1, grid_rest_hour_v1,
// grid_rest_baseline_v1, grid_stress_hour_z_v1, grid_day_stress_v1,
// grid_stress_p90_v1, grid_stress_spine_v1); Go resolves the awake windows
// (the same resolver as stress formula 4), assembles the inputs and writes.
// See docs/ai-plans/2026-12-16-unified-grid-phase3.md (revision 3 and the
// owner's decisions on the measurements).

const (
	// gridStressVersion is stress_version of the rows this layer writes.
	gridStressVersion = 1
	// gridStressLookbackDays: the badge reads the day index of D-60..D-1, and
	// each of those reads rest hours of the 29 days before it (live inputs
	// [from-89, to+1]).
	gridStressLookbackDays = 89
	// gridStressSpilloverDays is how many days after a date its inputs still
	// reach the day stress: the baseline (29 days) and the 60-day percentile.
	gridStressSpilloverDays = 90
	// gridStressEarlyHour: when the awake window of the day before is unknown
	// (imputed), a sample or workout before this local hour may still belong to
	// it.
	gridStressEarlyHour = 6

	gridStressWindowsTemp = "grid_stress_windows_tmp"
	gridStressSlotsTemp   = "grid_stress_slots_tmp"
	gridStressBaseTemp    = "grid_stress_base_tmp"
	gridStressDaysTemp    = "grid_stress_days_tmp"
	gridStressP90Temp     = "grid_stress_p90_tmp"
	gridStressCutsTemp    = "grid_stress_cuts_tmp"
)

// gridStressNow is the clock of the day-stress layer; tests replace it.
var gridStressNow = time.Now

// gridStressWriteEnabled switches the day-stress writes off. It is the
// rollback lever of revision 2 item 9 (an image on contract 34 with the
// stress writes off) and lets tests build the grid without the layer.
var gridStressWriteEnabled = true

// gridStressIdentityText is the day-stress part of the grid phase identity.
// Keep it in lockstep with the constants of the grid_*stress*/grid_rest_*
// macros. Rules 1 and 2 had no day stress and keep their exact text.
func gridStressIdentityText(v cacheMaintenanceVersions) string {
	if v.Grid < 3 {
		return ""
	}
	return fmt.Sprintf("\nstress=%d\nrest_steps_below=1000\nworkout_tail_min=30\nmin_buckets=%d"+
		"\nbase=D-29..D-7,day>=3h,days>=7\npreliminary=D-29..D-1,days>=3\nspread=1.4826*wmad,floor=3"+
		"\nindex=share z>1,rest>=4\nelevated=2h z>2|p90(D-60..D-1,>=20)\nlookback=%d",
		gridStressVersion, MinBucketsPerHour, gridStressLookbackDays)
}

// The upserts of the day-stress layer: its own columns, and only the flags the
// row does not carry yet. A partial grid rebuild restores the layer through them.
const (
	gridHourlyStressInsertSQL = `insert into grid_hourly_composites (date, local_hour, hour_utc, rest_hour, stress_z, day_stress_so_far,
			stress_version, flags, computed_at)`
	gridHourlyStressConflictSQL = `
		on conflict (date, local_hour) do update set
			rest_hour = excluded.rest_hour, stress_z = excluded.stress_z,
			day_stress_so_far = excluded.day_stress_so_far, stress_version = excluded.stress_version,
			flags = grid_hourly_composites.flags || array(select f from unnest(excluded.flags) with ordinality u(f, o)
				where f <> all(grid_hourly_composites.flags) order by o),
			computed_at = excluded.computed_at`
	gridDailyStressInsertSQL   = `insert into grid_daily_composites (date, day_stress, stress_version, rest_hours, flags, computed_at)`
	gridDailyStressConflictSQL = `
		on conflict (date) do update set
			day_stress = excluded.day_stress, stress_version = excluded.stress_version,
			rest_hours = excluded.rest_hours,
			flags = grid_daily_composites.flags || array(select f from unnest(excluded.flags) with ordinality u(f, o)
				where f <> all(grid_daily_composites.flags) order by o),
			computed_at = excluded.computed_at`
)

// rebuildGridStress writes the day-stress layer of from..to (today: completed
// hours only). It runs inside rebuildGridRangeInTx after the energy step and
// reads no composite table: it reads metric_points, the physical step hours,
// workouts and the awake windows live over [from-89, to+1], then upserts only
// its own columns (rest_hour, stress_z, day_stress_so_far, day_stress,
// rest_hours, stress_version, the rest baseline receipt) and appends its own
// stress_* flags without repeating any flag already on the row.
func (s *DB) rebuildGridStress(ctx context.Context, from, to string) error {
	if !gridStressWriteEnabled {
		return nil
	}
	loc := s.reportTZLocationContext(ctx)
	now := gridStressNow().In(loc)
	today := now.Format(isoDate)
	if to > today {
		to = today
	}
	if from > to {
		return nil
	}
	lo := subtractDays(from, gridStressLookbackDays)
	if err := s.gridStressWindows(ctx, lo, to, loc); err != nil {
		return err
	}
	exec := func(what, sql string, args ...any) error {
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			return fmt.Errorf("grid stress %s: %w", what, err)
		}
		return nil
	}
	tz := sqlTextLiteral(loc.String())
	nowSQL := "'" + now.UTC().Format(time.RFC3339Nano) + "'::timestamptz"
	hi, err := addDay(to)
	if err != nil {
		return err
	}
	dayRange := func(col, a, b string) string {
		return "substring(" + col + ",1,10) between " + sqlTextLiteral(a) + " and " + sqlTextLiteral(b)
	}
	series := func(a, b string) string {
		return "(select to_char(g::date,'YYYY-MM-DD') as date from generate_series(" + sqlTextLiteral(a) +
			"::date," + sqlTextLiteral(b) + "::date,'1 day') g)"
	}

	// Live inputs: heart rate [lo-2, to+2] (a window of D ends on D+1; one more
	// day each side for date strings whose stored offset is not the profile's),
	// steps and workouts [lo, to+1].
	hrLo, hrHi := subtractDays(lo, 2), subtractDays(to, -3)
	hr := "(select date, qty, quality from metric_points where metric_name = 'heart_rate' and date >= " +
		sqlTextLiteral(hrLo) + " and date < " + sqlTextLiteral(hrHi) + ")"
	steps := "(" + physicalStepHoursSQL(dayRange("p.date", lo, hi), "hourly_metrics", dayRange("hour", lo, hi)) + ") sh"
	workouts := "(select start_time, end_time from workouts where start_time < (" + sqlTextLiteral(subtractDays(to, -2)) +
		"::date::timestamp at time zone " + tz + ") and end_time > (" + sqlTextLiteral(subtractDays(lo, 1)) +
		"::date::timestamp at time zone " + tz + ") and end_time >= start_time)"
	windows := gridStressWindowsTemp
	estimates := "(" + dbtmetrics.GridHourHREstimateSQL(hr, windows, tz) + ")"
	rest := dbtmetrics.GridRestHourSQL(estimates, windows, steps, workouts, tz)
	for _, stmt := range []string{gridStressSlotsTemp, gridStressBaseTemp, gridStressDaysTemp, gridStressP90Temp, gridStressCutsTemp} {
		if err := exec("temp tables", "drop table if exists "+stmt); err != nil {
			return err
		}
	}
	// Slots that have not completed by now do not exist yet: a slot completes
	// when it ends or when its awake window ends (no later sample can change it).
	if err := exec("rest hours", "create temp table "+gridStressSlotsTemp+" on commit drop as select * from ("+rest+") r"+
		" where r.hour_start < "+nowSQL+" and (r.hour_end <= "+nowSQL+" or r.awake_end <= "+nowSQL+")"); err != nil {
		return err
	}
	base := dbtmetrics.GridRestBaselineSQL(
		"(select date, hr_est from "+gridStressSlotsTemp+" where rest_hour)",
		series(subtractDays(from, 60), to))
	if err := exec("baselines", "create temp table "+gridStressBaseTemp+" on commit drop as "+base); err != nil {
		return err
	}
	zSlots := "(" + dbtmetrics.GridStressHourZSQL(gridStressSlotsTemp, gridStressBaseTemp) + ")"
	noP90 := "(select null::text as date, null::float8 as p90, 0::bigint as days where false)"

	// Pass 1: the completed day index of from-60..to, for the 60-day percentile.
	days := dbtmetrics.GridDayStressSQL(zSlots, windows, gridStressBaseTemp, noP90,
		"(select date, -1 as cut_key, "+nowSQL+" as t, true as final from "+series(subtractDays(from, 60), to)+" d)")
	if err := exec("history", "create temp table "+gridStressDaysTemp+" on commit drop as "+days); err != nil {
		return err
	}
	if err := exec("p90", "create temp table "+gridStressP90Temp+" on commit drop as "+
		dbtmetrics.GridStressP90SQL(gridStressDaysTemp, series(from, to))); err != nil {
		return err
	}

	// Pass 2: every completed wall hour of from..to (cut at the end of the
	// hour) and the day itself (cut at now, final).
	spine := dbtmetrics.GridStressSpineSQL(series(from, to), tz, nowSQL)
	if err := exec("spine", "create temp table "+gridStressCutsTemp+" on commit drop as "+spine); err != nil {
		return err
	}
	cuts := "(select date, local_hour as cut_key, t, false as final from " + gridStressCutsTemp +
		" union all select date, -1, " + nowSQL + ", true from " + series(from, to) + " d)"
	scored := dbtmetrics.GridDayStressSQL(zSlots, windows, gridStressBaseTemp, gridStressP90Temp, cuts)

	// Hours: a wall hour of D shows the slot of D's own awake window that
	// completes in it (at the end of the slot or of the window; on a fall-back
	// day the later one), so the row never shows a slot its cut has not seen.
	// In whole-hour zones that is the slot starting in the hour; in a
	// fractional-offset zone a UTC slot straddles two wall hours and shows on
	// the later. An hour outside D's window has no z (stress_outside_awake).
	// Hours of D's window after midnight count only toward D's day value.
	if err := exec("hours", `with sc as (`+scored+`),
		done as (
			select z.*, (least(z.hour_end, z.awake_end) - interval '1 microsecond') at time zone `+tz+` as done_local
			  from `+zSlots+` z
		), slot as (
			select distinct on (date, done_date, done_hour) *
			  from (select d.*, to_char(d.done_local, 'YYYY-MM-DD') as done_date,
			               extract(hour from d.done_local)::int as done_hour from done d) x
			 where x.done_date = x.date
			 order by date, done_date, done_hour, hour_start desc
		), rows as (
			select sp.date, sp.local_hour, sp.hour_utc,
			       coalesce(sl.rest_hour, false) as rest_hour, sl.z,
			       sc.day_stress,
			       case when sl.date is null then array['stress_outside_awake'] else sl.flags end
			       || case when sp.repeated then array['stress_dst_repeated_hour'] else '{}'::text[] end
			       || sc.flags as flags
			  from `+gridStressCutsTemp+` sp
			  left join slot sl on sl.date = sp.date and sl.done_hour = sp.local_hour
			  join sc on sc.date = sp.date and sc.cut_key = sp.local_hour and not sc.final
		)
		`+gridHourlyStressInsertSQL+`
		select date, local_hour, hour_utc, rest_hour, z::real, day_stress::real, $1, flags, now() from rows
		`+gridHourlyStressConflictSQL, gridStressVersion); err != nil {
		return err
	}

	// Days: the index is NULL until the awake window has ended (today always).
	if err := exec("days", `with sc as (`+scored+`),
		steps_missing as (
			select distinct date from `+gridStressSlotsTemp+` where 'stress_missing_steps' = any(flags)
		), rows as (
			select sc.date, sc.day_stress, sc.rest_n,
			       case when m.date is not null then array['stress_missing_steps'] else '{}'::text[] end || sc.flags as flags
			  from sc left join steps_missing m on m.date = sc.date
			 where sc.final
		)
		`+gridDailyStressInsertSQL+`
		select date, day_stress::real, $1, rest_n::smallint, flags, now() from rows
		`+gridDailyStressConflictSQL, gridStressVersion); err != nil {
		return err
	}

	// Receipt: the rest baseline and the percentile each date was judged by.
	return exec("baseline receipt", `update grid_daily_baselines g set
			rest_hr_center = b.center, rest_hr_spread = b.spread, rest_base_days = b.days,
			rest_base_hours = b.hours, rest_base_kind = b.kind,
			stress_p90 = p.p90::real, stress_p90_days = p.days::smallint
		  from `+gridStressP90Temp+` p left join `+gridStressBaseTemp+` b on b.date = p.date
		 where g.date = p.date`)
}

// gridStressWindows resolves the awake window of every date lo..to with the
// resolver stress formula 4 uses (WakeTimesForDatesContext, resolveAwakeBounds)
// and keeps them in a temp table (date, awake_start, awake_end).
func (s *DB) gridStressWindows(ctx context.Context, lo, to string, loc *time.Location) error {
	var days []time.Time
	for d := lo; d <= to; {
		t, err := time.ParseInLocation(isoDate, d, loc)
		if err != nil {
			return err
		}
		days = append(days, t)
		next, err := addDay(d)
		if err != nil {
			return err
		}
		d = next
	}
	wakes, err := s.WakeTimesForDatesContext(ctx, days, loc)
	if err != nil {
		return fmt.Errorf("grid stress awake windows: %w", err)
	}
	if len(wakes) != len(days) {
		return fmt.Errorf("grid stress: resolved %d of %d awake windows", len(wakes), len(days))
	}
	for _, stmt := range []string{
		"drop table if exists " + gridStressWindowsTemp,
		"create temp table " + gridStressWindowsTemp + " (date text primary key, awake_start timestamptz, awake_end timestamptz) on commit drop",
	} {
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("grid stress windows table: %w", err)
		}
	}
	rows := make([][]any, len(days))
	for i, d := range days {
		start, end := resolveAwakeBounds(d, wakes[i].WakeHour, wakes[i].OnsetHour, loc)
		rows[i] = []any{d.Format(isoDate), start, end}
	}
	if _, err := s.pool.CopyFrom(ctx, pgx.Identifier{gridStressWindowsTemp},
		[]string{"date", "awake_start", "awake_end"}, pgx.CopyFromRows(rows)); err != nil {
		return fmt.Errorf("grid stress windows: %w", err)
	}
	if _, err := s.pool.Exec(ctx, "analyze "+gridStressWindowsTemp); err != nil {
		return fmt.Errorf("grid stress windows: %w", err)
	}
	return nil
}
