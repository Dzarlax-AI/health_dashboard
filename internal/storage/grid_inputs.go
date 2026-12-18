package storage

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"health-receiver/internal/health"
)

// gridInputsRuleVersion identifies how grid_daily_inputs rows are built: the
// date's raw-point values (freshDayFromRaw), the per-source-max daily sums of
// night_sleep_total and nap_total, the daily AVG of wrist_temperature and the
// hourly active energy and the per-source sleep breakdown of the date
// (intradayPartialSum, sleepSourcesOnDate), exactly as the
// briefing read them from the raw tables (stage 6v).
const gridInputsRuleVersion = 1

// gridInputsIdentityText is the raw-input part of the grid phase identity.
// Rules 1 to 7 had none and keep their exact text.
func gridInputsIdentityText(v cacheMaintenanceVersions) string {
	if v.Grid < 8 {
		return ""
	}
	return fmt.Sprintf("\ninputs=%d", gridInputsRuleVersion)
}

// storedInputsWindowDays is how far back the briefing window reads the stored
// sums: metricPointDailySums and fetchDailyMetricByDate read [D-30, D].
const storedInputsWindowDays = 30

// freshDayJSON is dayRow as stored in grid_daily_inputs.fresh.
type freshDayJSON struct {
	HRV         *float64 `json:"hrv"`
	RHR         *float64 `json:"rhr"`
	Sleep       *float64 `json:"sleep_total"`
	Deep        *float64 `json:"sleep_deep"`
	REM         *float64 `json:"sleep_rem"`
	Core        *float64 `json:"sleep_core"`
	Unspecified *float64 `json:"sleep_unspecified"`
	Awake       *float64 `json:"sleep_awake"`
	Steps       *float64 `json:"steps"`
	Calories    *float64 `json:"calories"`
	Exercise    *float64 `json:"exercise_min"`
	SpO2        *float64 `json:"spo2"`
	VO2         *float64 `json:"vo2"`
	Resp        *float64 `json:"resp"`
	HRVN        int      `json:"hrv_n"`
	RHRN        int      `json:"rhr_n"`
	RespN       int      `json:"resp_n"`
	SpO2N       int      `json:"spo2_n"`
}

func freshDayToJSON(r *dayRow) freshDayJSON {
	return freshDayJSON{HRV: r.hrv, RHR: r.rhr, Sleep: r.slp, Deep: r.deep, REM: r.rem, Core: r.core,
		Unspecified: r.unspecified, Awake: r.awake, Steps: r.steps, Calories: r.cal, Exercise: r.ex,
		SpO2: r.spo2, VO2: r.vo2, Resp: r.resp, HRVN: r.hrvN, RHRN: r.rhrN, RespN: r.respN, SpO2N: r.spo2N}
}

func (j freshDayJSON) dayRow() *dayRow {
	return &dayRow{hrv: j.HRV, rhr: j.RHR, slp: j.Sleep, deep: j.Deep, rem: j.REM, core: j.Core,
		unspecified: j.Unspecified, awake: j.Awake, steps: j.Steps, cal: j.Calories, ex: j.Exercise,
		spo2: j.SpO2, vo2: j.VO2, resp: j.Resp, hrvN: j.HRVN, rhrN: j.RHRN, respN: j.RespN, spo2N: j.SpO2N}
}

// storedInputs is the raw-table part of the briefing window of one date as the
// grid pass stored it: the fresh values of the date, the dated night and nap
// sums and wrist temperature of [D-30, D] (most recent first, at most 30) and
// the date's hourly active energy.
type storedInputs struct {
	date              string
	fresh             *dayRow
	night, nap        []health.DatedSample
	napToday          float64
	wrist             []datedDailyValue
	activeEnergyToday float64
	sleepSources      []health.SleepSourceSummary
}

// stepsToday is GetTodayStepCount of the date: the fresh step total, 0 without one.
func (in *storedInputs) stepsToday() float64 {
	if in.fresh == nil || in.fresh.steps == nil {
		return 0
	}
	return *in.fresh.steps
}

type storedInputsKey struct{}

func withStoredInputs(ctx context.Context, in *storedInputs) context.Context {
	return context.WithValue(ctx, storedInputsKey{}, in)
}

// storedInputsFrom is the stored inputs of date carried by ctx, or nil.
func storedInputsFrom(ctx context.Context, date string) *storedInputs {
	in, _ := ctx.Value(storedInputsKey{}).(*storedInputs)
	if in == nil || in.date != date {
		return nil
	}
	return in
}

// gridFreshKey carries, inside the pass, the fresh values just read for the
// inputs row so the readiness window of the same date does not read them again.
type gridFreshKey struct{}

type gridFresh struct {
	date string
	row  *dayRow
}

// freshDayFor is freshDayFromRaw of date, taken from the stored inputs or the
// pass's own read when ctx carries them.
func (s *DB) freshDayFor(ctx context.Context, date string) *dayRow {
	if in := storedInputsFrom(ctx, date); in != nil {
		return in.fresh
	}
	if f, _ := ctx.Value(gridFreshKey{}).(*gridFresh); f != nil && f.date == date {
		return f.row
	}
	return s.freshDayFromRaw(date)
}

// gridInputsRange is the range part of the grid_daily_inputs rows of
// from..last: the dated sums and the observed dates, read for the whole range
// at once. They group by date, so each value equals the read of its own date.
type gridInputsRange struct {
	night, nap, wrist map[string]float64
	observed          map[string]bool
	// fresh holds freshDayFromRaw of every date of the range, read per metric
	// for the whole range; a date without a value has no entry (nil row).
	fresh map[string]*dayRow
}

func (r *gridInputsRange) value(m map[string]float64, d string) *float64 {
	if v, ok := m[d]; ok {
		return &v
	}
	return nil
}

func (s *DB) readGridInputsRange(ctx context.Context, from, last string) (*gridInputsRange, error) {
	r := &gridInputsRange{}
	for _, metric := range []string{"night_sleep_total", "nap_total"} {
		rows, err := s.pool.Query(ctx, `
			SELECT d, MAX(source_sum)
			FROM (
				SELECT SUBSTRING(date,1,10) AS d, source, SUM(qty) AS source_sum
				FROM metric_points
				WHERE metric_name = $1 AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3 AND qty > 0 AND quality = 'ok'
				GROUP BY d, source
			) sub
			GROUP BY d`, metric, from, last)
		if err != nil {
			return nil, fmt.Errorf("grid inputs %s: %w", metric, err)
		}
		m, err := collectDatedFloats(rows)
		if err != nil {
			return nil, fmt.Errorf("grid inputs %s: %w", metric, err)
		}
		if metric == "nap_total" {
			r.nap = m
		} else {
			r.night = m
		}
	}
	rows, err := s.pool.Query(ctx, `
		SELECT SUBSTRING(date,1,10), AVG(qty)
		FROM metric_points
		WHERE metric_name = 'wrist_temperature' AND SUBSTRING(date,1,10) >= $1 AND SUBSTRING(date,1,10) <= $2 AND qty > 0 AND quality = 'ok'
		GROUP BY SUBSTRING(date,1,10)`, from, last)
	if err != nil {
		return nil, fmt.Errorf("grid inputs wrist: %w", err)
	}
	if r.wrist, err = collectDatedFloats(rows); err != nil {
		return nil, fmt.Errorf("grid inputs wrist: %w", err)
	}
	rows, err = s.pool.Query(ctx, `SELECT DISTINCT SUBSTRING(hour,1,10) FROM hourly_metrics
		WHERE SUBSTRING(hour,1,10) >= $1 AND SUBSTRING(hour,1,10) <= $2`, from, last)
	if err != nil {
		return nil, fmt.Errorf("grid inputs observed: %w", err)
	}
	dates, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("grid inputs observed: %w", err)
	}
	r.observed = make(map[string]bool, len(dates))
	for _, d := range dates {
		r.observed[d] = true
	}
	if !gridFreshRangeDisabled {
		if r.fresh, err = s.readFreshRange(ctx, from, last); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// gridFreshRangeDisabled makes the inputs step read each date's fresh values
// on its own (parity tests only).
var gridFreshRangeDisabled bool

// readFreshRange is freshDayFromRaw of every date of from..last, one query
// per metric. Each query groups by date, so a date's value comes from exactly
// the points (and, for sums, the per-source totals) its own read selects.
func (s *DB) readFreshRange(ctx context.Context, from, last string) (map[string]*dayRow, error) {
	out := map[string]*dayRow{}
	row := func(d string) *dayRow {
		if out[d] == nil {
			out[d] = &dayRow{}
		}
		return out[d]
	}
	for i, sp := range freshDaySpecs(&dayRow{}) {
		var query string
		switch {
		case sp.metric == "step_count":
			query = "select day, source_total from (" + physicalStepTotalsSQL("substring(date,1,10) between $1 and $2", "hourly_metrics", "substring(hour,1,10) between $1 and $2") + ") totals"
		case sp.isSum:
			query = freshRangeSumSQL(sp.metric)
		default:
			query = `
				SELECT SUBSTRING(date,1,10), AVG(qty), COUNT(*)
				FROM metric_points
				WHERE metric_name=$1 AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3 AND qty > 0 AND quality = 'ok'
				GROUP BY 1`
		}
		args := []any{sp.metric, from, last}
		if sp.metric == "step_count" {
			args = args[1:]
		}
		rows, err := s.pool.Query(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("grid fresh %s: %w", sp.metric, err)
		}
		for rows.Next() {
			var d string
			var v *float64
			var n int
			dest := []any{&d, &v}
			if !sp.isSum {
				dest = append(dest, &n)
			}
			if err := rows.Scan(dest...); err != nil {
				rows.Close()
				return nil, fmt.Errorf("grid fresh %s: %w", sp.metric, err)
			}
			if v == nil {
				continue
			}
			// The spec of the same index on this date's row.
			dsp := freshDaySpecs(row(d))[i]
			if dsp.count != nil {
				*dsp.count = n
			}
			dsp.set(*v)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("grid fresh %s: %w", sp.metric, err)
		}
	}
	for d, r := range out {
		if *r == (dayRow{hrvN: r.hrvN, rhrN: r.rhrN, respN: r.respN, spo2N: r.spo2N}) {
			delete(out, d)
		}
	}
	return out, nil
}

// storeGridInputsDay writes the inputs row of date and returns ctx carrying the
// date's fresh values for the readiness window of the same date.
func (s *DB) storeGridInputsDay(ctx context.Context, r *gridInputsRange, date string, provisional bool) (context.Context, error) {
	var fresh *dayRow
	if r.fresh != nil {
		fresh = r.fresh[date]
	} else {
		fresh = s.freshDayFromRaw(date)
	}
	var freshDoc json.RawMessage
	if fresh != nil {
		b, err := json.Marshal(freshDayToJSON(fresh))
		if err != nil {
			return ctx, err
		}
		freshDoc = b
	}
	active := s.intradayPartialSum(date, "active_energy")
	sources, err := s.sleepSourcesOnDate(ctx, date)
	if err != nil {
		return ctx, fmt.Errorf("grid inputs sleep sources %s: %w", date, err)
	}
	if sources == nil {
		sources = []health.SleepSourceSummary{}
	}
	sourcesDoc, err := json.Marshal(sources)
	if err != nil {
		return ctx, err
	}
	_, err = s.pool.Exec(ctx, `insert into grid_daily_inputs (date, observed, fresh, night_sleep_total, nap_total,
		wrist_temp, active_energy_today, sleep_sources, rule_version, provisional, computed_at)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,now())`,
		date, r.observed[date], freshDoc, r.value(r.night, date), r.value(r.nap, date), r.value(r.wrist, date),
		active, json.RawMessage(sourcesDoc), gridInputsRuleVersion, provisional)
	if err != nil {
		return ctx, fmt.Errorf("grid inputs %s: %w", date, err)
	}
	return context.WithValue(ctx, gridFreshKey{}, &gridFresh{date: date, row: fresh}), nil
}

func collectDatedFloats(rows pgx.Rows) (map[string]float64, error) {
	out := map[string]float64{}
	defer rows.Close()
	for rows.Next() {
		var d string
		var v *float64
		if err := rows.Scan(&d, &v); err != nil {
			return nil, err
		}
		if v != nil {
			out[d] = *v
		}
	}
	return out, rows.Err()
}

// readStoredInputs reads the stored inputs of the briefing window of date. It
// returns nil when the date has no row, when a date of [D-30, D] has no row
// (the pass has not covered the window; dates before the profile's first
// daily_scores date have no data and need none), or when the date's row is
// provisional while the date is in the past.
func (s *DB) readStoredInputs(ctx context.Context, date string) (*storedInputs, error) {
	from := subtractDays(date, storedInputsWindowDays)
	var first, firstDaily *string
	if err := s.pool.QueryRow(ctx, `select (select min(date) from grid_daily_inputs), (select min(date) from daily_scores)`).Scan(&first, &firstDaily); err != nil {
		return nil, err
	}
	if first == nil || *first > date {
		return nil, nil
	}
	lo := from
	if *first > lo {
		// The window starts before the stored rows: only a profile whose
		// history starts there too has nothing earlier to read.
		if firstDaily == nil || *firstDaily < *first {
			return nil, nil
		}
		lo = *first
	}
	rows, err := s.pool.Query(ctx, `select date, fresh, night_sleep_total, nap_total, wrist_temp, active_energy_today, sleep_sources, provisional
		from grid_daily_inputs where date >= $1 and date <= $2 order by date desc`, lo, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	in := &storedInputs{date: date}
	count := 0
	found := false
	for rows.Next() {
		var d string
		var fresh []byte
		var night, nap, wrist *float64
		var active float64
		var sources []byte
		var provisional bool
		if err := rows.Scan(&d, &fresh, &night, &nap, &wrist, &active, &sources, &provisional); err != nil {
			return nil, err
		}
		count++
		if d == date {
			found = true
			if provisional && date < s.TodayContext(ctx) {
				return nil, nil
			}
			if len(fresh) > 0 {
				var j freshDayJSON
				if err := json.Unmarshal(fresh, &j); err != nil {
					return nil, fmt.Errorf("stored inputs %s: %w", date, err)
				}
				in.fresh = j.dayRow()
			}
			in.activeEnergyToday = active
			if err := json.Unmarshal(sources, &in.sleepSources); err != nil {
				return nil, fmt.Errorf("stored inputs %s: %w", date, err)
			}
			if len(in.sleepSources) == 0 {
				in.sleepSources = nil
			}
			if nap != nil {
				in.napToday = *nap
			}
		}
		if night != nil && len(in.night) < storedInputsWindowDays {
			in.night = append(in.night, health.DatedSample{Date: d, Val: *night})
		}
		if nap != nil && len(in.nap) < storedInputsWindowDays {
			in.nap = append(in.nap, health.DatedSample{Date: d, Val: *nap})
		}
		if wrist != nil && len(in.wrist) < storedInputsWindowDays {
			in.wrist = append(in.wrist, datedDailyValue{date: d, val: *wrist})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !found || count != daysBetween(lo, date) {
		return nil, nil
	}
	return in, nil
}

// latestObservedGridDateSQL is the newest date with an hourly observation as
// the grid pass saw it, so a briefing whose raw tables are cleared keeps its date.
const latestObservedGridDateSQL = "select max(date) from grid_daily_inputs where observed"
