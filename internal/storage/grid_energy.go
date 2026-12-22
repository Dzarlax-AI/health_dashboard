package storage

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// Unified grid, phase 2: the energy bank per wall hour. Hour h of day D is the
// day's energy_bank_v3 run with only day D's inputs cut at the end of the hour:
// the active kcal so far and the sustained HR load of D's awake window so far.
// See docs/ai-plans/2026-12-16-unified-grid-phase2.md (revision 3).

const (
	gridHRLoadTempTable     = "grid_hr_load_tmp"
	gridEnergyDayTempTable  = "grid_energy_day_tmp"
	gridEnergyMinFormula    = 6
	gridEnergyUnsupported   = "energy_formula_unsupported"
	gridEnergyWindowLeft    = "window_continues"
	gridEnergyKcalReconcile = "kcal_reconciled"
)

// gridHRHour is the sustained HR load of one wall hour, cut at its end.
type gridHRHour struct {
	date  string
	hour  int
	load  *string // shortest-decimal text of the float8 load; the SQL casts it to real
	flags []string
	// beforeWake: the hour ends at or before the start of D's awake window. The
	// night of D is not over yet as of that instant, so the live bank still holds
	// yesterday's value (no restore, no drain).
	beforeWake bool
}

// gridHourlyHRLoad cuts the awake-window HR series of every date at the end of
// every wall hour and evaluates stress formula 4 (briefing_stress_signals) on
// the cut. Gates follow loadStressInputs/sustainedRangeSignals at the instant t
// = end of the hour: fewer than 8 covered hours is data_accruing before the
// awake window ends and stale_stress after it; a cold baseline or an empty
// series is stale_stress; a cut without a finite z is stale_stress (as the day
// writer's loadUnmeasured). Read-only: no decision-journal rows.
func (s *DB) gridHourlyHRLoad(ctx context.Context, from, to string, now time.Time) ([]gridHRHour, error) {
	loc := s.reportTZLocationContext(ctx)
	var dates []string
	for d := from; d <= to; {
		dates = append(dates, d)
		next, err := addDay(d)
		if err != nil {
			return nil, err
		}
		d = next
	}
	plan, windows, err := s.sustainedHRLoadCore(ctx, dates, loc, false)
	if err != nil {
		return nil, fmt.Errorf("grid hr load core: %w", err)
	}
	firsts, err := s.gridCoveredHourStarts(ctx, plan, windows)
	if err != nil {
		return nil, err
	}
	threshold, err := s.energyZThresholdContext(ctx)
	if err != nil {
		return nil, err
	}

	type cut struct{ warmup bool }
	var hours []gridHRHour
	var cuts []cut
	var ids []int32
	var zn, zp []int32
	var zv []float64
	for _, p := range plan {
		for h := 0; h < 24; h++ {
			t := time.Date(p.day.Year(), p.day.Month(), p.day.Day(), h+1, 0, 0, 0, loc)
			if t.After(now) {
				break
			}
			row := gridHRHour{date: p.date, hour: h, flags: []string{}, beforeWake: !t.After(p.start)}
			covered := 0
			for _, first := range firsts[p.n] {
				if first.Before(t) {
					covered++
				}
			}
			ended := !t.Before(p.end)
			switch {
			case covered < health.MinHRCoverageHours:
				if ended {
					row.flags = append(row.flags, "stale_stress")
				} else {
					row.flags = append(row.flags, "data_accruing")
				}
			case p.gated != "" || len(p.hourZ) == 0:
				row.flags = append(row.flags, "stale_stress")
			default:
				n := int32(len(cuts))
				ids = append(ids, n)
				k := 0
				for i, stat := range p.series {
					if i < len(p.hourZ) && gridBucketBeforeCut(stat.Hour, t, ended) {
						k++
						zn, zp, zv = append(zn, n), append(zp, int32(k)), append(zv, p.hourZ[i])
					}
				}
				hours = append(hours, row)
				cuts = append(cuts, cut{warmup: p.warmup})
				if h == 23 && !ended {
					hours[len(hours)-1].flags = append(hours[len(hours)-1].flags, gridEnergyWindowLeft)
				}
				continue
			}
			if h == 23 && !ended {
				row.flags = append(row.flags, gridEnergyWindowLeft)
			}
			hours = append(hours, row)
			cuts = append(cuts, cut{})
		}
	}
	if len(ids) > 0 {
		thresholds := make([]float64, len(ids))
		for i := range thresholds {
			thresholds[i] = threshold
		}
		rows, err := s.pool.Query(ctx, `with series as (
			select t.n, array_agg(t.z order by t.p) as hour_z
			  from unnest($1::int[], $2::int[], $3::float8[]) as t(n, p, z) group by t.n
		), inputs as (
			select u.n, s.hour_z, u.threshold, null::float8 as temp, null::float8 as resp,
			       null::float8 as hrv_drop, null::float8 as rhr, null::float8 as day_hr
			  from unnest($4::int[], $5::float8[]) as u(n, threshold)
			  left join series s on s.n = u.n
		), scored(n, load, signals) as (`+dbtmetrics.BriefingStressSignalsBatchSQL("inputs")+`)
		select n, load::text, signals from scored order by n`, zn, zp, zv, ids, thresholds)
		if err != nil {
			return nil, fmt.Errorf("grid hr load signals: %w", err)
		}
		defer rows.Close()
		seen := 0
		for rows.Next() {
			var n int32
			var load *string
			var signals []string
			if err := rows.Scan(&n, &load, &signals); err != nil {
				return nil, err
			}
			// A scored cut's id is its index in hours (both grow together).
			i := int(n)
			if i < 0 || i >= len(hours) || hours[i].load != nil {
				return nil, fmt.Errorf("unexpected grid hr load row %d", n)
			}
			seen++
			row := &hours[i]
			flags := []string{}
			if cuts[i].warmup {
				flags = append(flags, "calibration_warmup")
			}
			if load == nil {
				flags = append(flags, "stale_stress")
			}
			flags = append(flags, currentStressFlags(signals)...)
			row.flags = append(flags, row.flags...)
			row.load = load
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if seen != len(ids) {
			return nil, fmt.Errorf("returned %d of %d grid hr load rows", seen, len(ids))
		}
	}
	return hours, nil
}

// gridCoveredHourStarts returns, per plan date, the earliest ok heart-rate
// sample of every covered clock hour of the awake window: the hour counts
// toward HRCoverageHours from that instant on. Same selection as
// sustainedRangeCoverage (text window bounds, SUBSTRING hour key).
func (s *DB) gridCoveredHourStarts(ctx context.Context, plan []*sustainedRangeDate, windows []sustainedAwakeWindow) (map[int][]time.Time, error) {
	ns := make([]int32, len(plan))
	los := make([]string, len(plan))
	his := make([]string, len(plan))
	for i, p := range plan {
		ns[i], los[i], his[i] = int32(p.n), windows[p.u].lo, windows[p.u].hi
	}
	rows, err := s.pool.Query(ctx, `
		SELECT w.n, c.first_at
		  FROM unnest($1::int[], $2::text[], $3::text[]) AS w(n, lo, hi)
		 CROSS JOIN LATERAL (
		       SELECT SUBSTRING(s.date, 1, 13) AS hour_key,
		              coalesce(min(case when pg_input_is_valid(s.date, 'timestamp with time zone')
		                                then s.date::timestamptz end), w.lo::timestamptz) AS first_at
		         FROM (SELECT p.date FROM metric_points p
		                WHERE p.metric_name = 'heart_rate'
		                  AND p.quality = 'ok'
		                  AND p.date >= w.lo
		                  AND p.date <  w.hi
		               OFFSET 0) s
		        GROUP BY 1) c
		 ORDER BY w.n, c.first_at`, ns, los, his)
	if err != nil {
		return nil, fmt.Errorf("grid hr coverage: %w", err)
	}
	defer rows.Close()
	out := map[int][]time.Time{}
	for rows.Next() {
		var n int32
		var first time.Time
		if err := rows.Scan(&n, &first); err != nil {
			return nil, err
		}
		out[int(n)] = append(out[int(n)], first)
	}
	return out, rows.Err()
}

// gridEnergyHoursSQL fills the energy columns of every wall hour of from..to
// (today: completed hours only) from the day runs in gridEnergyDayTempTable and
// the hour loads in gridHRLoadTempTable.
func gridEnergyHoursSQL(from, to, tz, today string, nowHour int) string {
	kcal := "e.kcal"
	alphaFactor := "d.alpha_used"
	drain := dbtmetrics.EnergyBankDrainSQL(kcal, "e.hr_load", alphaFactor, "d.beta", "d.stress_enabled")
	return `with spine as (
    select to_char(g::date,'YYYY-MM-DD') as date, h as local_hour,
           ((g::date + make_interval(hours => h))::timestamp at time zone ` + tz + `) as hour_utc
      from generate_series(` + sqlTextLiteral(from) + `::date, ` + sqlTextLiteral(to) + `::date, '1 day') g
     cross join generate_series(0,23) h
     where to_char(g::date,'YYYY-MM-DD') < ` + sqlTextLiteral(today) + ` or h < ` + strconv.Itoa(nowHour) + `
), running as (
    select s.date, s.local_hour, s.hour_utc,
           (sum(m.active_kcal) over (partition by s.date order by s.local_hour))::text::real::text::float8 as so_far
      from spine s left join grid_hourly_measured m using (date, local_hour)
), inputs as (
    select r.date, r.local_hour, r.hour_utc,
           -- The end of a completed day is the day value itself (the bank of the
           -- day is the reference); a different running sum is flagged.
           case when r.local_hour = 23 and r.date < ` + sqlTextLiteral(today) + ` then ds.calories::text::float8
                else r.so_far end as kcal,
           r.local_hour = 23 and r.date < ` + sqlTextLiteral(today) + `
             and ((ds.calories is null) is distinct from (r.so_far is null)
                  or abs(ds.calories::text::float8 - r.so_far) > 0.5) as reconciled,
           l.hr_load, coalesce(l.flags, '{}'::text[]) as hr_flags, coalesce(l.before_wake, false) as before_wake
      from running r
      left join daily_scores ds on ds.date = r.date
      left join ` + gridHRLoadTempTable + ` l on l.date = r.date and l.local_hour = r.local_hour
), e as (
    select * from inputs
), stepped as (
    select e.date, e.local_hour, e.hour_utc, e.hr_load, d.formula_version, d.state,
           case when e.before_wake then 0.0 else d.restore_delta end as restore_delta,
           -- Before wake the night is not over: the bank holds yesterday's value.
           case when d.quality is null or e.before_wake then 0.0 else coalesce(` + drain + `, 0.0) end as drain,
           -- Before wake the night is not over: show what the reader saw last
           -- evening (yesterday's end-of-day bank), else the day's incoming bank.
           -- The day run's own start may differ; the step happens at wake.
           case when e.before_wake then coalesce(p.signed_bank, d.incoming)
                else ` + dbtmetrics.EnergyBankStepSQL("d.incoming", "d.quality", drain) + ` end as bank,
           d.sleep_flags
           || case when e.before_wake then array['sleep_pending'] else '{}'::text[] end
           || case when e.kcal is null then array['activity_pending'] else '{}'::text[] end
           || e.hr_flags
           || case when e.reconciled then array['` + gridEnergyKcalReconcile + `'] else '{}'::text[] end
           || case when d.state = 'stale' then array['energy_stale'] else '{}'::text[] end as energy_flags
      from e join ` + gridEnergyDayTempTable + ` d on d.target_day = e.date::date
      left join ` + gridEnergyDayTempTable + ` p on p.target_day = e.date::date - 1 and p.state <> 'stale'
)
select date, local_hour, hour_utc, hr_load, formula_version, restore_delta, drain,
       case when state = 'stale' then null else
         (sign(bank)*floor(abs(bank)) + case when abs(bank)-floor(abs(bank)) >= 0.5 then sign(bank) else 0 end)::smallint end as bank,
       energy_flags
  from stepped`
}

// gridEnergyDays runs energy_bank_v3 for every date of from..to with the
// current energy config, on the same inputs as readEnergyBankSQL(date, cfg,
// nil), and keeps what the hours need in gridEnergyDayTempTable.
func (s *DB) gridEnergyDays(ctx context.Context, from, to string, cfg EnergyConfig) error {
	goals := s.productArchiveRelation(ctx, "sleep_goal", "tenant_native_sleep_goal_v1")
	q := `create temp table ` + gridEnergyDayTempTable + ` on commit drop as
with dts as (
    -- One day before from: its end-of-day bank is shown before wake on from.
    select g::date as d from generate_series(` + sqlTextLiteral(from) + `::date - 1, ` + sqlTextLiteral(to) + `::date, '1 day') g
), energy_run as (
    select ''::text as profile, dts.d::text as capture_id, dts.d as target_day,
           'current'::text as snapshot_kind, $1::int as formula_version,
           $2::float8 as alpha, f.factor, $4::bool as stress_enabled, $5::float8 as beta
      from dts cross join lateral (` + dbtmetrics.EnergyAlphaFactorSQL("daily_scores", "dts.d", "$1::int", "$3::float8") + `) f
), goals as (
    select effective_date::text as from_day, goal_hours::float8 as hours from ` + goals + `
), energy_days as (
    select ''::text as profile, r.capture_id, x.date::date as day,
           x.sleep_total::text::float8 as sleep_total, x.sleep_deep::text::float8 as deep,
           x.sleep_rem::text::float8 as rem, x.sleep_awake::text::float8 as awake,
           x.sleep_core::text::float8 as core, x.calories::text::float8 as active_kcal,
           x.sustained_hr_load::text::float8 as hr_load, x.stress_flags,
           (select g.hours from goals g where g.from_day <= x.date order by g.from_day desc limit 1) as sleep_need
      from energy_run r join ` + dailySleepSQL("d.calories, d.sustained_hr_load, d.stress_flags") + ` x
        on x.date between (r.target_day - 20)::text and r.target_day::text
), energy_result as (` + dbtmetrics.EnergyBankSQL("energy_run", "energy_days") + `)
select r.target_day, r.formula_version, r.state, r.signed_bank, r.alpha_used,
       r.incoming, r.effective_quality as quality, r.restore_delta,
       $5::float8 as beta, $4::bool as stress_enabled,
       array(select f from unnest(r.flags) f where f in ('missing_sleep_input','efficiency_unknown','duration_only')) as sleep_flags
  from energy_result r`
	for _, stmt := range []string{"drop table if exists " + gridEnergyDayTempTable} {
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	_, err := s.pool.Exec(ctx, q, cfg.FormulaVersion, cfg.Alpha, cfg.AlphaFactor, cfg.StressDrainEnabled, cfg.Beta)
	if err != nil {
		return fmt.Errorf("grid energy days: %w", err)
	}
	return nil
}

// The upserts of the energy layer: its own columns, its flags after those
// already on the row. A partial grid rebuild restores the layer through them.
const (
	gridHourlyEnergyInsertSQL = `insert into grid_hourly_composites (date, local_hour, hour_utc, energy_bank, energy_drain, energy_restore,
			energy_version, hr_load_z, flags, computed_at)`
	gridHourlyEnergyConflictSQL = `
		on conflict (date, local_hour) do update set
			energy_bank = excluded.energy_bank, energy_drain = excluded.energy_drain,
			energy_restore = excluded.energy_restore, energy_version = excluded.energy_version,
			hr_load_z = excluded.hr_load_z,
			flags = coalesce(grid_hourly_composites.flags, '{}'::text[]) || excluded.flags,
			computed_at = excluded.computed_at`
	gridDailyEnergyInsertSQL   = `insert into grid_daily_composites (date, energy_eod, energy_version, flags, computed_at)`
	gridDailyEnergyConflictSQL = `
		on conflict (date) do update set energy_eod = excluded.energy_eod, energy_version = excluded.energy_version,
			flags = coalesce(grid_daily_composites.flags, '{}'::text[]) || excluded.flags,
			computed_at = excluded.computed_at`
)

// rebuildGridEnergy writes the energy layer of from..to: the hour loads, the
// day runs, then every wall hour (missing composite rows are created) and the
// day's end value. Runs inside rebuildGridRangeInTx after the composites.
func (s *DB) rebuildGridEnergy(ctx context.Context, from, to string) error {
	cfg := s.GetEnergyConfig()
	loc := s.reportTZLocationContext(ctx)
	now := time.Now().In(loc)
	today := now.Format(isoDate)
	if to > today {
		to = today
	}
	if from > to {
		return nil
	}
	between := "date between " + sqlTextLiteral(from) + " and " + sqlTextLiteral(to)
	if cfg.FormulaVersion < gridEnergyMinFormula {
		_, err := s.pool.Exec(ctx, `update grid_daily_composites set flags = array_append(coalesce(flags,'{}'), '`+
			gridEnergyUnsupported+`') where `+between)
		return err
	}
	hours, err := s.gridHourlyHRLoad(ctx, from, to, now)
	if err != nil {
		return err
	}
	for _, stmt := range []string{
		"drop table if exists " + gridHRLoadTempTable,
		"create temp table " + gridHRLoadTempTable + " (date text, local_hour int, hr_load double precision, flags text[], before_wake boolean) on commit drop",
	} {
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("grid hr load temp table: %w", err)
		}
	}
	if len(hours) > 0 {
		rows := make([][]any, len(hours))
		var loads []*string
		for i, h := range hours {
			rows[i] = []any{h.date, h.hour, nil, h.flags, h.beforeWake}
			loads = append(loads, h.load)
		}
		if _, err := s.pool.CopyFrom(ctx, pgx.Identifier{gridHRLoadTempTable},
			[]string{"date", "local_hour", "hr_load", "flags", "before_wake"}, pgx.CopyFromRows(rows)); err != nil {
			return fmt.Errorf("grid hr load rows: %w", err)
		}
		// The load goes through real exactly as the day writer stores it
		// (shortest-decimal text -> real), then back to float8 as the solver reads it.
		dates := make([]string, len(hours))
		hrs := make([]int32, len(hours))
		for i, h := range hours {
			dates[i], hrs[i] = h.date, int32(h.hour)
		}
		if _, err := s.pool.Exec(ctx, `update `+gridHRLoadTempTable+` t set hr_load = u.load::real::text::float8
			from unnest($1::text[], $2::int[], $3::text[]) u(date, local_hour, load)
			where t.date = u.date and t.local_hour = u.local_hour and u.load is not null`, dates, hrs, loads); err != nil {
			return fmt.Errorf("grid hr load values: %w", err)
		}
	}
	if err := s.gridEnergyDays(ctx, from, to, cfg); err != nil {
		return err
	}
	tz := sqlTextLiteral(loc.String())
	energy := gridEnergyHoursSQL(from, to, tz, today, now.Hour())
	if _, err := s.pool.Exec(ctx, `with en as (`+energy+`)
		`+gridHourlyEnergyInsertSQL+`
		select date, local_hour, hour_utc, bank, drain::real, restore_delta::real, formula_version, hr_load::real,
			energy_flags, now() from en
		`+gridHourlyEnergyConflictSQL); err != nil {
		return fmt.Errorf("grid hourly energy: %w", err)
	}
	if _, err := s.pool.Exec(ctx, gridDailyEnergyInsertSQL+`
		select d.target_day::text, case when d.state = 'stale' then null else d.signed_bank::smallint end,
		       d.formula_version, case when d.state = 'stale' then array['energy_stale'] else '{}'::text[] end, now()
		  from `+gridEnergyDayTempTable+` d where d.target_day::text < `+sqlTextLiteral(today)+`
		   and d.target_day >= `+sqlTextLiteral(from)+`::date
		`+gridDailyEnergyConflictSQL); err != nil {
		return fmt.Errorf("grid daily energy: %w", err)
	}
	return nil
}

// gridEnergyIdentityText is the energy part of the grid phase identity. Rule 1
// (phase 1) had no energy and keeps its exact text.
func gridEnergyIdentityText(v cacheMaintenanceVersions) string {
	if v.Grid < 2 {
		return ""
	}
	d := DefaultEnergyConfig()
	return fmt.Sprintf("\nenergy=%d\nalpha=%g\nalpha_factor=%g\nbeta=%g\nstress_drain=%t\nz_threshold=%g",
		v.Energy, d.Alpha, d.AlphaFactor, d.Beta, d.StressDrainEnabled, v.SustainedZ)
}

// gridBucketBeforeCut reports whether an HR bucket [start, start+1h) belongs to
// the cut ending at t. Buckets start on whole UTC hours, so in a zone with a
// fractional offset a bucket can straddle the local cut; it counts only once
// it has ended, so no sample after the cut changes an earlier hour. Once the
// awake window has ended (ended) the series holds no sample after its end and
// every bucket counts, which keeps the last hour equal to the day bank.
func gridBucketBeforeCut(start, t time.Time, ended bool) bool {
	if !start.Before(t) {
		return false
	}
	return ended || !start.Add(time.Hour).After(t)
}
