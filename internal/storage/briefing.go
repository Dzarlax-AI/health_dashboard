package storage

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"health-receiver/internal/health"
)

// rawMetricsFromDailyScores reads 30 days of pre-aggregated metrics from the
// daily_scores cache in a single query. Returns nil if the cache is empty or
// has no usable rows (cold start).
func (s *DB) rawMetricsFromDailyScores(lastDate string) *health.RawMetrics {
	return s.rawMetricsFromDailyScoresAt(lastDate, true)
}

// rawMetricsFromDailyScoresAt builds the same 30-day cache-backed window for
// a supplied date. Serving and historical evaluation call it with
// includeFreshLatest=true so the selected day's cached values and sample
// counts can be overlaid with date-bounded points. This reconstructs the
// selected date from retained data; it is not an as-of-time replay.
func (s *DB) rawMetricsFromDailyScoresAt(lastDate string, includeFreshLatest bool) *health.RawMetrics {
	d, _ := s.rawMetricsFromDailyScoresAtErr(lastDate, includeFreshLatest)
	return d
}

// rawMetricsFromDailyScoresAtErr is rawMetricsFromDailyScoresAt with the read error returned: a nil
// result with a nil error is a cold cache, a non-nil error is a failed read.
func (s *DB) rawMetricsFromDailyScoresAtErr(lastDate string, includeFreshLatest bool) (*health.RawMetrics, error) {
	return s.rawMetricsFromDailyScoresContext(context.Background(), lastDate, includeFreshLatest)
}

func (s *DB) rawMetricsFromDailyScoresContext(parent context.Context, lastDate string, includeFreshLatest bool) (*health.RawMetrics, error) {
	ctx, cancel := queryCtxFrom(parent)
	defer cancel()
	// A committed withdrawal may precede the cache rebuild. During that
	// interval the raw reader can still supply any surviving HRV samples.
	all, err := readDailyCatalogRows(ctx, s, `
		SELECT date, CASE WHEN repair.key IS NULL THEN hrv_avg END, rhr_avg, sleep_total, sleep_deep, sleep_rem,
		       sleep_core, sleep_unspecified, sleep_awake, steps, calories, exercise_min,
		       spo2_avg, vo2_avg, resp_avg, baseline_hr_overnight
		FROM %s AS daily_scores
		LEFT JOIN settings repair ON repair.key=$3 || daily_scores.date
		WHERE date >= $1 AND date <= $2
		  AND (hrv_avg IS NOT NULL OR sleep_total IS NOT NULL OR steps IS NOT NULL)
		ORDER BY date DESC
		LIMIT 30`, scanDailyScoreRow,
		subtractDays(lastDate, 29), lastDate, hrvRepairKeyPrefix)
	if err != nil {
		return nil, err
	}
	// appendIfPositive only appends real positive values — NULL or zero days
	// are skipped so they don't dilute averages used in scoring. Each legacy
	// slice therefore compacts its own missing days: Awake[0] and Sleep[0]
	// may be different nights. Sleep analysis, the headline and alerts read
	// the calendar-aligned d.Daily rows instead (health/aligned_daily.go);
	// keep every value on its own date there.
	appendIfPositive := func(dst *[]float64, p *float64) {
		if p != nil && *p > 0 {
			*dst = append(*dst, *p)
		}
	}

	// For the requested latest day, daily_scores may be stale (backfill hasn't
	// run yet after a sync). Read date-bounded metric_points directly; offline
	// historical reconstruction also needs their sample counts for confidence.
	var freshToday *dayRow
	if includeFreshLatest {
		freshToday = s.freshDayFor(parent, lastDate)
	}
	if freshToday != nil && (len(all) == 0 || all[0].date != lastDate) {
		// An ingest may reach metric_points before daily_scores. The fresh
		// selected date must still be the first day in the evidence window.
		all = append([]dailyScoreRow{{date: lastDate}}, all...)
		if len(all) > 30 {
			all = all[:30]
		}
	}
	if len(all) == 0 {
		return nil, nil
	}

	days, err := s.sleepDays(ctx, subtractDays(lastDate, 30), lastDate)
	if err != nil {
		return nil, err
	}

	if day, ok := days[lastDate]; ok && freshToday != nil {
		own := *freshToday // the row may be shared with the grid pass
		own.slp, own.deep, own.rem, own.core, own.unspecified, own.awake = &day.Total, day.Deep, day.REM, day.Core, day.Unspecified, day.Awake
		freshToday = &own
	}

	d := &health.RawMetrics{LastDate: lastDate}
	if freshToday != nil && all[0].date == lastDate {
		all[0].rhr = coalesce(freshToday.rhr, all[0].rhr)
	}
	if err := s.oneDeviceRestingHR(ctx, all); err != nil {
		return nil, fmt.Errorf("resting heart rate by device: %w", err)
	}
	for i := range all {
		r := all[i]
		isLatest := i == 0 && r.date == lastDate
		if isLatest && freshToday != nil {
			// Override stale daily_scores with fresh hourly data for today.
			r.hrv = coalesce(freshToday.hrv, r.hrv)
			r.slp = coalesce(freshToday.slp, r.slp)
			r.deep = coalesce(freshToday.deep, r.deep)
			r.rem = coalesce(freshToday.rem, r.rem)
			r.core = coalesce(freshToday.core, r.core)
			r.unspecified = coalesce(freshToday.unspecified, r.unspecified)
			r.awake = coalesce(freshToday.awake, r.awake)
			r.steps = coalesce(freshToday.steps, r.steps)
			r.cal = coalesce(freshToday.cal, r.cal)
			r.ex = coalesce(freshToday.ex, r.ex)
			r.spo2 = coalesce(freshToday.spo2, r.spo2)
			r.vo2 = coalesce(freshToday.vo2, r.vo2)
			r.resp = coalesce(freshToday.resp, r.resp)
		}
		if day, ok := days[r.date]; ok {
			r.slp, r.deep, r.rem, r.core, r.unspecified, r.awake = &day.Total, day.Deep, day.REM, day.Core, day.Unspecified, day.Awake
		}
		all[i] = r
		d.Daily = append(d.Daily, dailyHealthMetrics(r))
		appendIfPositive(&d.HRV, r.hrv)
		appendIfPositive(&d.RHR, r.rhr)
		appendIfPositive(&d.Sleep, r.slp)
		appendIfPositive(&d.Deep, r.deep)
		appendIfPositive(&d.REM, r.rem)
		appendIfPositive(&d.Awake, r.awake)
		if r.steps != nil && *r.steps >= 0 {
			d.Steps = append(d.Steps, *r.steps)
		}
		appendIfPositive(&d.Cal, r.cal)
		appendIfPositive(&d.Exercise, r.ex)
		appendIfPositive(&d.SpO2, r.spo2)
		appendIfPositive(&d.VO2, r.vo2)
		appendIfPositive(&d.Resp, r.resp)
	}

	// StepsWithDates and HRVWithDates — last 7 rows with actual data.
	for _, r := range all {
		if len(d.StepsWithDates) >= 7 {
			break
		}
		if r.steps != nil && *r.steps >= 0 {
			d.StepsWithDates = append(d.StepsWithDates, health.DatedSample{Date: r.date, Val: *r.steps})
		}
		if r.hrv != nil && *r.hrv > 0 {
			d.HRVWithDates = append(d.HRVWithDates, health.DatedSample{Date: r.date, Val: *r.hrv})
		}
	}

	// night_sleep_total / nap_total live in metric_points only (no
	// daily_scores column yet), so the cached path needs a separate
	// fetch. Empty slices when iOS hasn't synced new-format data —
	// callers fall back to d.Sleep.
	// NapToday is point-in-time (today only) so the dashboard badge
	// can't latch onto a prior day's nap. Slice filters qty>0 → its
	// index 0 is the latest day someone napped, not necessarily today.
	// Stage 6v: the briefing takes them from the stored inputs rows.
	if in := storedInputsFrom(parent, lastDate); in != nil {
		d.NightSleepByDate = in.night
		d.Nap = datedValues(in.nap)
		d.NapToday = in.napToday
	} else {
		d.NightSleepByDate = s.metricPointDailySums("night_sleep_total", lastDate, 30)
		d.Nap = datedValues(s.metricPointDailySums("nap_total", lastDate, 30))
		d.NapToday = s.metricPointDailyPoint("nap_total", lastDate)
	}
	d.NightSleepByDate = nightsOfSleepDays(d.NightSleepByDate, days)
	if day, ok := days[lastDate]; ok {
		d.NapToday = day.Nap
	}
	d.NightSleep = datedValues(d.NightSleepByDate)
	// Formula 5: heart rate and HRV are night values; the evidence reads the night of lastDate.
	if err := s.attachNightVitals(ctx, d); err != nil {
		log.Printf("readiness night vitals (date=%s): %v", lastDate, err)
		return nil, err
	}
	latestEvidence, freshEvidence := nightEvidenceRows(d, all[0], freshToday)
	evidence, err := readinessEvidenceSQL(ctx, s.pool, lastDate, latestEvidence, freshEvidence)
	if err != nil {
		log.Printf("readiness evidence (date=%s): %v", lastDate, err)
		return nil, err
	}
	d.ReadinessEvidence = evidence
	health.MarkNightEvidence(d)

	return d, nil
}

type dailyScoreRow struct {
	date                                               string
	hrv, rhr, slp, deep, rem, core, unspecified, awake *float64
	steps, cal, ex, spo2, vo2, resp                    *float64
	nightHR                                            *float64
}

func scanDailyScoreRow(row pgx.CollectableRow) (dailyScoreRow, error) {
	var r dailyScoreRow
	err := row.Scan(&r.date, &r.hrv, &r.rhr, &r.slp, &r.deep, &r.rem, &r.core,
		&r.unspecified, &r.awake, &r.steps, &r.cal, &r.ex, &r.spo2, &r.vo2, &r.resp, &r.nightHR)
	return r, err
}

func dailyHealthMetrics(r dailyScoreRow) health.DailyHealthMetrics {
	return health.DailyHealthMetrics{
		Date:        r.date,
		HRV:         positivePtr(r.hrv),
		RHR:         positivePtr(r.rhr),
		Sleep:       positivePtr(r.slp),
		Deep:        positivePtr(r.deep),
		REM:         positivePtr(r.rem),
		Core:        positivePtr(r.core),
		Unspecified: positivePtr(r.unspecified),
		Awake:       nonNegativePtr(r.awake),
		Steps:       nonNegativePtr(r.steps),
		Calories:    positivePtr(r.cal),
		Exercise:    positivePtr(r.ex),
		SpO2:        positivePtr(r.spo2),
		VO2:         positivePtr(r.vo2),
		Resp:        positivePtr(r.resp),
		WristTemp:   nil,
	}
}

func positivePtr(v *float64) *float64 {
	if v == nil || *v <= 0 {
		return nil
	}
	return v
}

func nonNegativePtr(v *float64) *float64 {
	if v == nil || *v < 0 {
		return nil
	}
	return v
}

// metricPointDailyPoint returns the per-source-MAX daily SUM for a single
// metric on a specific date (`date` = YYYY-MM-DD). Returns 0 when there is
// no row — callers use this for "today only" badges where falling back to
// the most-recent prior day would be wrong (e.g. the nap badge on the
// dashboard sleep card).
func (s *DB) metricPointDailyPoint(metric, date string) float64 {
	ctx, cancel := queryCtx()
	defer cancel()
	var v *float64
	err := s.pool.QueryRow(ctx, `
		SELECT MAX(source_sum)
		FROM (
			SELECT source, SUM(qty) AS source_sum
			FROM metric_points
			WHERE metric_name = $1 AND SUBSTRING(date,1,10) = $2 AND qty > 0 AND quality = 'ok'
			GROUP BY source
		) sub`,
		metric, date).Scan(&v)
	if err != nil || v == nil {
		return 0
	}
	return *v
}

// metricPointDailySums returns up to `days` per-day SUM totals (most-recent
// first) for a single metric, read directly from metric_points with the
// standard preferred-source aggregation (MAX of per-source SUM). Used for
// metrics that are not yet cached in daily_scores — currently
// night_sleep_total and nap_total.
func (s *DB) metricPointDailySums(metric, lastDate string, days int) []health.DatedSample {
	ctx, cancel := queryCtx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT d, MAX(source_sum)
		FROM (
			SELECT SUBSTRING(date,1,10) AS d, source, SUM(qty) AS source_sum
			FROM metric_points
			WHERE metric_name = $1 AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3 AND qty > 0 AND quality = 'ok'
			GROUP BY d, source
		) sub
		GROUP BY d
		ORDER BY d DESC
		LIMIT $4`,
		metric, subtractDays(lastDate, days), lastDate, days)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []health.DatedSample
	for rows.Next() {
		var v health.DatedSample
		if err := rows.Scan(&v.Date, &v.Val); err == nil {
			out = append(out, v)
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("metricPointDailySums %s: %v", metric, err)
		return nil
	}
	return out
}

// rawMetricsFromPoints reads raw metric time-series from metric_points using
// per-metric queries. This is the fallback path when daily_scores cache is cold.
func (s *DB) rawMetricsFromPoints(lastDate string) *health.RawMetrics {
	return s.rawMetricsFromPointsContext(context.Background(), lastDate)
}

func (s *DB) rawMetricsFromPointsContext(parent context.Context, lastDate string) *health.RawMetrics {
	ctx, cancel := queryCtxFrom(parent)
	defer cancel()

	// Inside a grid pass every date's window comes from one read of the range.
	batch := gridPointsBatchFrom(parent, s, lastDate)
	getDailyWithDates := func(metric string, days int, agg string) []health.DatedSample {
		if batch != nil {
			return batch.series(metric, lastDate, days)
		}
		var err error
		var rows pgx.Rows
		quantityPredicate := dailyMetricQuantityPredicate(metric)
		if metric == "step_count" {
			rows, err = s.pool.Query(ctx, physicalStepTotalsSQL("substring(date,1,10) between $1 and $2", "hourly_metrics", "substring(hour,1,10) between $1 and $2")+" order by day desc limit $3", subtractDays(lastDate, days), lastDate, days)
		} else if agg == "SUM" {
			sleepDedup := sleepDedupClause(metric)
			r, e := s.pool.Query(ctx, fmt.Sprintf(`
				SELECT d, MAX(source_sum)
				FROM (
					SELECT SUBSTRING(date,1,10) AS d, source, SUM(qty) AS source_sum
					FROM metric_points
					WHERE metric_name = $1 AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3 AND %s AND quality = 'ok' %s
					GROUP BY d, source
				) sub
				GROUP BY d
				ORDER BY d DESC
				LIMIT $4`, quantityPredicate, sleepDedup),
				metric, subtractDays(lastDate, days), lastDate, days)
			rows = r
			err = e
		} else {
			r, e := s.pool.Query(ctx, fmt.Sprintf(`
				SELECT SUBSTRING(date,1,10), `+agg+`(qty)
				FROM metric_points
				WHERE metric_name = $1 AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3 AND %s AND quality = 'ok'
				GROUP BY SUBSTRING(date,1,10)
				ORDER BY SUBSTRING(date,1,10) DESC
				LIMIT $4`, quantityPredicate),
				metric, subtractDays(lastDate, days), lastDate, days)
			rows = r
			err = e
		}
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []health.DatedSample
		for rows.Next() {
			var dv health.DatedSample
			if err := rows.Scan(&dv.Date, &dv.Val); err == nil {
				out = append(out, dv)
			}
		}
		if err := rows.Err(); err != nil {
			log.Printf("rawMetricsFromPoints %s: %v", metric, err)
			return nil
		}
		return out
	}

	series := map[string][]health.DatedSample{
		"hrv":         getDailyWithDates("heart_rate_variability", 30, "AVG"),
		"rhr":         getDailyWithDates("resting_heart_rate", 30, "AVG"),
		"sleep":       getDailyWithDates("sleep_total", 30, "SUM"),
		"deep":        getDailyWithDates("sleep_deep", 30, "SUM"),
		"rem":         getDailyWithDates("sleep_rem", 30, "SUM"),
		"core":        getDailyWithDates("sleep_core", 30, "SUM"),
		"unspecified": getDailyWithDates("sleep_unspecified", 30, "SUM"),
		"awake":       getDailyWithDates("sleep_awake", 30, "SUM"),
		"steps":       getDailyWithDates("step_count", 30, "SUM"),
		"calories":    getDailyWithDates("active_energy", 30, "SUM"),
		"exercise":    getDailyWithDates("apple_exercise_time", 30, "SUM"),
		"spo2":        getDailyWithDates("blood_oxygen_saturation", 30, "AVG"),
		"vo2":         getDailyWithDates("vo2_max", 30, "AVG"),
		"resp":        getDailyWithDates("respiratory_rate", 30, "AVG"),
		"wrist_temp":  getDailyWithDates("wrist_temperature", 30, "AVG"),
		"night_sleep": getDailyWithDates("night_sleep_total", 30, "SUM"),
		"nap":         getDailyWithDates("nap_total", 30, "SUM"),
	}

	var napToday float64
	if batch != nil {
		napToday = batch.values["nap_total"][lastDate]
	} else {
		napToday = s.metricPointDailyPoint("nap_total", lastDate)
	}
	out := &health.RawMetrics{
		LastDate: lastDate,
		Daily:    mergeDatedMetrics(series),
		HRV:      datedValues(series["hrv"]),
		RHR:      datedValues(series["rhr"]),
		Sleep:    datedValues(series["sleep"]),
		Deep:     datedValues(series["deep"]),
		REM:      datedValues(series["rem"]),
		Awake:    datedValues(series["awake"]),
		// New-format split written by health-sync iOS — see RawMetrics doc.
		NightSleep:       datedValues(series["night_sleep"]),
		NightSleepByDate: series["night_sleep"],
		Nap:              datedValues(series["nap"]),
		NapToday:         napToday,
		Steps:            datedValues(series["steps"]),
		Cal:              datedValues(series["calories"]),
		Exercise:         datedValues(series["exercise"]),
		SpO2:             datedValues(series["spo2"]),
		VO2:              datedValues(series["vo2"]),
		Resp:             datedValues(series["resp"]),
		WristTemp:        datedValues(series["wrist_temp"]),
		StepsWithDates:   firstDated(series["steps"], 7),
		HRVWithDates:     firstDated(series["hrv"], 7),
	}
	if err := s.attachNightVitals(ctx, out); err != nil {
		log.Printf("readiness night vitals (date=%s): %v", lastDate, err)
		return nil
	}
	// The pass has already read the date's fresh values for its inputs row.
	latestEvidence, freshEvidence := nightEvidenceRows(out, dailyScoreRow{date: lastDate}, s.freshDayFor(parent, lastDate))
	evidence, err := readinessEvidenceSQL(ctx, s.pool, lastDate, latestEvidence, freshEvidence)
	if err != nil {
		log.Printf("readiness evidence (date=%s): %v", lastDate, err)
		return nil
	}
	out.ReadinessEvidence = evidence
	health.MarkNightEvidence(out)
	return out
}

// nightEvidenceRows replaces the HRV and heart-rate evidence inputs by the night of d.LastDate (formula 5):
// present = the night is eligible, sample_count = the night's n, source_date = the wake date. A missing
// night is a missing component; the day averages never stand in for it. Sleep and the rest are unchanged.
func nightEvidenceRows(d *health.RawMetrics, latest dailyScoreRow, fresh *dayRow) (dailyScoreRow, *dayRow) {
	if !d.NightWindow {
		return latest, fresh
	}
	var hrv, rhr *float64
	var hrvN, rhrN int
	if len(d.NightHRV) > 0 && d.NightHRV[0].Date == d.LastDate {
		v := d.NightHRV[0].Value
		hrv, hrvN = &v, d.NightHRV[0].N
	}
	if len(d.NightHR) > 0 && d.NightHR[0].Date == d.LastDate {
		v := d.NightHR[0].Value
		rhr, rhrN = &v, d.NightHR[0].N
	}
	latest.hrv, latest.rhr = hrv, rhr
	f := dayRow{}
	if fresh != nil {
		f = *fresh
	}
	f.hrv, f.rhr, f.hrvN, f.rhrN = hrv, rhr, hrvN, rhrN
	return latest, &f
}

func dailyMetricQuantityPredicate(metric string) string {
	if metric == "sleep_awake" {
		return "qty >= 0"
	}
	return "qty > 0"
}

func datedValues(in []health.DatedSample) []float64 {
	out := make([]float64, 0, len(in))
	for _, value := range in {
		out = append(out, value.Val)
	}
	return out
}

func firstDated(in []health.DatedSample, n int) []health.DatedSample {
	if len(in) <= n {
		return in
	}
	return in[:n]
}

func mergeDatedMetrics(series map[string][]health.DatedSample) []health.DailyHealthMetrics {
	byDate := make(map[string]*health.DailyHealthMetrics)
	valuePtr := func(value float64) *float64 {
		v := value
		return &v
	}
	for metric, values := range series {
		for _, value := range values {
			row := byDate[value.Date]
			if row == nil {
				row = &health.DailyHealthMetrics{Date: value.Date}
				byDate[value.Date] = row
			}
			switch metric {
			case "hrv":
				row.HRV = valuePtr(value.Val)
			case "rhr":
				row.RHR = valuePtr(value.Val)
			case "sleep":
				row.Sleep = valuePtr(value.Val)
			case "deep":
				row.Deep = valuePtr(value.Val)
			case "rem":
				row.REM = valuePtr(value.Val)
			case "core":
				row.Core = valuePtr(value.Val)
			case "unspecified":
				row.Unspecified = valuePtr(value.Val)
			case "awake":
				row.Awake = valuePtr(value.Val)
			case "steps":
				row.Steps = valuePtr(value.Val)
			case "calories":
				row.Calories = valuePtr(value.Val)
			case "exercise":
				row.Exercise = valuePtr(value.Val)
			case "spo2":
				row.SpO2 = valuePtr(value.Val)
			case "vo2":
				row.VO2 = valuePtr(value.Val)
			case "resp":
				row.Resp = valuePtr(value.Val)
			case "wrist_temp":
				row.WristTemp = valuePtr(value.Val)
			}
		}
	}
	dates := make([]string, 0, len(byDate))
	for date := range byDate {
		dates = append(dates, date)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dates)))
	out := make([]health.DailyHealthMetrics, 0, len(dates))
	for _, date := range dates {
		out = append(out, *byDate[date])
	}
	return out
}

// intradayPartialSum returns today's accumulated total for a SUM metric
// read from hourly_metrics. Steps pick one source per hour. Active energy picks the
// PREFERRED source for the day — Apple Watch first, then iPhone, falling
// back to the source with the highest daily total when neither is present.
// This mirrors buildDailyMetricCol exactly, so the intraday numerator
// stays consistent with the chronic denominator computed via daily_scores.
// Returns 0 when no data is present yet (e.g. early morning before any sync).
func (s *DB) intradayPartialSum(date, metric string) float64 {
	if metric == "step_count" {
		return s.GetTodayStepCount(date)
	}
	ctx, cancel := queryCtx()
	defer cancel()
	var v *float64
	query := `
		WITH source_totals AS (
			SELECT source, SUM(avg_val) AS source_total
			FROM hourly_metrics
			WHERE metric_name = $1
			  AND SUBSTRING(hour, 1, 10) = $2
			  AND avg_val > 0
			GROUP BY source
		)
		SELECT COALESCE(
			(SELECT source_total FROM source_totals
			  WHERE ` + sourcePriorityCondition("source", sumSourcePriority[0]) + `
			  ORDER BY source_total DESC LIMIT 1),
			(SELECT source_total FROM source_totals
			  WHERE ` + sourcePriorityCondition("source", sumSourcePriority[1]) + `
			  ORDER BY source_total DESC LIMIT 1),
			(SELECT MAX(source_total) FROM source_totals)
		)`
	err := s.pool.QueryRow(ctx, query, metric, date).Scan(&v)
	if err != nil || v == nil {
		return 0
	}
	return *v
}

// chronicAvg returns the 28-day average daily total of a daily_scores column
// (e.g. "steps", "calories"), excluding today so the chronic baseline is not
// biased by an active morning. Used as ACWR denominator in Energy Bank
// (Gabbett 2016 acute:chronic workload ratio).
func (s *DB) chronicAvg(lastDate, col string) float64 {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.chronicAvgContext(ctx, lastDate, col)
}

func (s *DB) chronicAvgContext(ctx context.Context, lastDate, col string) float64 {
	var v *float64
	q := fmt.Sprintf(`
		SELECT AVG(%s) FROM daily_scores
		WHERE SUBSTRING(date, 1, 10) >= $1
		  AND SUBSTRING(date, 1, 10) <= $2
		  AND %s IS NOT NULL AND %s > 0`,
		col, col, col)
	err := s.pool.QueryRow(ctx, q,
		subtractDays(lastDate, 28), subtractDays(lastDate, 1)).Scan(&v)
	if err != nil || v == nil {
		return 0
	}
	return *v
}

// GetHealthBriefing fetches raw metric time series from the DB and delegates
// all scoring and insight computation to the health package.
// lang selects the output language ("en", "ru", "sr").
func (s *DB) GetHealthBriefing(lang string) (*health.BriefingResponse, error) {
	return s.GetHealthBriefingContext(context.Background(), lang)
}

// GetHealthBriefingContext lets the caller stop waiting for a pool read.
func (s *DB) GetHealthBriefingContext(parent context.Context, lang string) (*health.BriefingResponse, error) {
	return s.fullBriefing(parent, lang, false)
}

func (s *DB) fullBriefing(ctx context.Context, lang string, strict bool) (*health.BriefingResponse, error) {
	return s.readBriefingFlight(ctx, lang, strict, func(parent context.Context) (*health.BriefingResponse, error) {
		parent = withBriefingNightMemo(parent)
		briefing, err := s.healthBriefingWithoutLatestOpts(parent, lang, strict)
		if err == nil && briefing != nil {
			defer StageTimingsFrom(parent).Track("latest_values")()
			ctx, cancel := queryCtxFrom(parent)
			defer cancel()
			s.AttachLatestValues(ctx, briefing)
		}
		return briefing, err
	})
}

func (s *DB) healthBriefingWithoutLatest(parent context.Context, lang string) (*health.BriefingResponse, error) {
	return s.healthBriefingWithoutLatestOpts(parent, lang, false)
}

func (s *DB) healthBriefingWithoutLatestOpts(parent context.Context, lang string, strict bool) (*health.BriefingResponse, error) {
	if briefing, handled, _, err := s.sleepRolloutBriefingOpts(parent, lang, false, strict); handled || err != nil {
		return briefing, err
	}
	return s.getHealthBriefingOpts(parent, lang, nil, nil, strict)
}

func (s *DB) getHealthBriefing(lang string, currentEnergy *localShadowCurrentEnergy, sleep *rolloutBriefingSleep) (*health.BriefingResponse, error) {
	return s.getHealthBriefingOpts(context.Background(), lang, currentEnergy, sleep, false)
}

// getHealthBriefingOpts is getHealthBriefing. The released routes answer "No
// health data yet" for any failure to read the newest observed day; strict (the
// screen path) does so only when there is no such day, and returns every other
// error, so a screen never publishes an empty briefing over a failed read.
// storedMorningReadDisabled makes the briefing take the computing path; the
// parity tests compare both paths on one database. Production never sets it.
var storedMorningReadDisabled bool

func (s *DB) getHealthBriefingOpts(parent context.Context, lang string, currentEnergy *localShadowCurrentEnergy, sleep *rolloutBriefingSleep, strict bool) (*health.BriefingResponse, error) {
	timings := StageTimingsFrom(parent)
	ctx, cancel := queryCtxFrom(parent)
	defer cancel()
	// Bound the briefing to the newest observed day in the aggregate caches.
	var lastDate *string
	if currentEnergy != nil {
		lastDate = &currentEnergy.date
	} else {
		endLatest := timings.Track("latest_date")
		err := s.pool.QueryRow(ctx, latestBriefingDateSQL).Scan(&lastDate)
		endLatest()
		if strict && err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("latest briefing date: %w", err)
		}
		if err != nil || lastDate == nil {
			return &health.BriefingResponse{Greeting: "Welcome! No health data yet."}, nil
		}
	}

	// Independent read-only parts run next to the main reads on a pool and in
	// their original order inside a transaction (see readLane). The aux lane
	// reads the Energy Bank activity inputs and the sleep regularity index;
	// the illness lane reads the check-in and the illness evidence, which
	// depend only on the briefing date and the rollout sleep night.
	date := *lastDate
	bindBriefingNightMemo(ctx, s, date)
	// Stage 6a: the grid pass stores the morning of every date (readiness,
	// its night input, illness). The ordinary briefing reads that row instead
	// of recomputing the night vitals and the illness evidence; a date the
	// pass has not written yet, and the rollout and local-shadow briefings,
	// keep the computing path.
	var stored *storedMorning
	var inputs *storedInputs
	if sleep == nil && currentEnergy == nil && !storedMorningReadDisabled {
		endStored := timings.Track("stored_morning")
		m, err := s.readStoredMorning(ctx, date)
		endStored()
		if err != nil {
			if strict {
				return nil, err
			}
			log.Printf("[GRID] briefing stored morning: %v", err)
		}
		if m != nil {
			stored = m
			ctx = withStoredMorning(ctx, m)
			// The briefing results of the same date (grid rule 7, stage 6g).
			endStored = timings.Track("stored_briefing")
			b, err := s.readStoredBriefing(ctx, date)
			endStored()
			if err != nil {
				if strict {
					return nil, err
				}
				log.Printf("[GRID] briefing stored results: %v", err)
			}
			ctx = withStoredBriefing(ctx, b)
			// The raw-table inputs of the window (grid rule 8, stage 6v).
			endStored = timings.Track("stored_inputs")
			in, err := s.readStoredInputs(ctx, date)
			endStored()
			if err != nil {
				if strict {
					return nil, err
				}
				log.Printf("[GRID] briefing stored inputs: %v", err)
			}
			if in != nil {
				inputs = in
				ctx = withStoredInputs(ctx, in)
			}
		}
	}
	aux := startReadLane(s, func() (briefingAuxReads, error) {
		return s.briefingAuxReads(timings, date, sleep == nil, inputs), nil
	})
	defer aux.wait()
	illnessLane := startReadLane(s, func() (briefingIllnessReads, error) {
		return s.briefingIllnessReads(ctx, timings, date, sleep, stored)
	})
	defer illnessLane.wait()

	// Try reading 30-day metric history from daily_scores (1 query).
	// Fall back to per-metric queries against metric_points if cache is cold.
	endWindow := timings.Track("daily_window")
	data, _ := s.rawMetricsFromDailyScoresContext(ctx, date, true)
	if data == nil {
		data = s.rawMetricsFromPointsContext(ctx, date)
	}
	endWindow()
	if data == nil {
		// Both loaders return nil when a required read fails (logged there); fail the request, do not panic.
		return nil, fmt.Errorf("briefing metrics for %s unavailable", *lastDate)
	}

	if sleep != nil {
		if err := s.applyLocalShadowSleep(ctx, data, sleep.blocks); err != nil {
			return nil, err
		}
	}

	// Supplement wrist_temperature (not in daily_scores) for anomaly detection.
	endWrist := timings.Track("wrist_temp")
	s.supplementWristTempFrom(data, *lastDate, storedInputsFrom(ctx, *lastDate))
	endWrist()

	// Energy Bank activity inputs and the sleep regularity index (aux lane).
	auxReads, _ := aux.result()
	data.StepsToday = auxReads.stepsToday
	data.ActiveEnergyToday = auxReads.activeEnergyToday

	if sleep == nil && auxReads.sriOK {
		v := auxReads.sri
		data.SleepRegularityIndex = &v
		data.SleepRegularityNights = auxReads.sriNights
	}

	endProjection := timings.Track("readiness_projection")
	var projection health.ReadinessProjection
	var projectionSource string
	var err error
	if stored != nil {
		// The grid evaluated the readiness macro on this input in the pass.
		projection, projectionSource = stored.projection, ProvenanceGo
	} else {
		projection, projectionSource, err = s.morningReadinessProjectionSource(ctx, data)
	}
	endProjection()
	if err != nil {
		return nil, err
	}
	endCompute := timings.Track("compute_briefing")
	resp, err := s.computeBriefingSQL(ctx, data, lang, &projection)
	endCompute()
	if err != nil {
		return nil, err
	}
	resp.SleepRegularityIndex = data.SleepRegularityIndex
	resp.SleepRegularityNights = data.SleepRegularityNights
	if resp.Sleep != nil && data.ReadinessEvidence != nil {
		latest := data.ReadinessEvidence.SleepDuration
		if latest.Present && latest.Value != nil && latest.SourceDate == *lastDate {
			value := *latest.Value
			resp.Sleep.LatestTotal = &value
			resp.Sleep.LatestDate = latest.SourceDate
		}
	}

	// EnergyBank v2 half-cutover (PR #43): when a v2 snapshot exists
	// for `lastDate`, override the displayed bank/capacity/drain with
	// the v2 numbers but leave ActionVerdict + VerdictReason on the
	// v1 readiness-derived path. Reasoning: we have <1 week of v2
	// distribution data, so the v1 verdict thresholds [25, 45, 60]
	// can't be safely re-applied to the v2 [0, 100] scale yet; mixing
	// half-calibrated verdicts into AI/Telegram outputs would degrade
	// the recommendations. Components are dropped — they describe v1
	// inputs and would visibly contradict the new numbers in the
	// dashboard <details>. The v2 hourly chart (PR #42) provides the
	// new breakdown via `components` JSONB.
	//
	// Final cutover (verdict thresholds re-tuned on real distribution)
	// tracked in Todoist 6gc2R6692674v3Gf.
	//
	// `lastDate` (NOT today-in-TZ) is the lookup key, deliberately —
	// when HAE is mid-sync and today has no data yet, the briefing's
	// whole frame is yesterday, and the override should match that
	// frame. Looking up "today" instead would split frame and override
	// across day boundaries.
	needGuidance := false
	var heldFlags []string
	endSnapshot := timings.Track("energy_snapshot")
	if lastDate != nil {
		var snap *LatestEnergySnapshot
		var err error
		if currentEnergy != nil {
			snap = &currentEnergy.LatestEnergySnapshot
		} else {
			ctxSnap, cancelSnap := queryCtx()
			snap, err = s.GetLatestEnergySnapshotForDate(ctxSnap, *lastDate)
			cancelSnap()
		}
		if err != nil {
			// Don't break the briefing on a transient pool/scan error;
			// fall through to v1 numbers, but surface so an operator
			// can investigate sustained failures.
			log.Printf("[ENERGY_V2] briefing override read (date=%s): %v", *lastDate, err)
		}
		// A partial sync may deliver daytime metrics before a night or
		// a snapshot exists. Use the same dated fallback as a held row.
		if err == nil && snap == nil && resp.EnergyBank == nil && len(lastNightSleep(data)) == 0 {
			heldFlags = []string{"missing_sleep_input"}
		}
		if err != nil || snap == nil {
			// The bank frame has no numbers of its own (energyBankBase): no
			// snapshot of the day (or no readable one), no bank.
			resp.EnergyBank = nil
		}
		if err == nil && snap != nil && slices.Contains(snap.Flags, "missing_sleep_input") {
			heldFlags = currentStressFlags(snap.Flags)
		}
		if err == nil && snap != nil && ((currentEnergy != nil && currentEnergy.state == "stale") || slices.Contains(snap.Flags, energySnapshotStaleFlag)) {
			resp.EnergyBankStatus = "stale"
			resp.EnergyBank = nil
		} else if err == nil && snap != nil && resp.EnergyBank == nil {
			// Observed reserves stand alone when the legacy verdict lacks inputs.
			// Retrospective estimates retain the existing projection and missing-RHR rules.
			if !slices.Contains(snap.Flags, "backfilled") || currentEnergy != nil || len(data.RHR) == 0 {
				d, derr := s.energySnapshotDisplay(snap)
				if derr != nil {
					endSnapshot()
					return nil, derr
				}
				display := *d.Display
				resp.EnergyBankCurrent = &display
			}
		} else if err == nil && snap != nil && resp.EnergyBank != nil {
			// Clamp, drain floor, capacity, morning level, band and fill come
			// from the energy_display_v1 macro (no Go arithmetic here).
			d, derr := s.energySnapshotDisplay(snap)
			if derr != nil {
				endSnapshot()
				return nil, derr
			}
			resp.EnergyBank.Current = *d.Display
			resp.EnergyBank.Capacity = *d.Capacity
			resp.EnergyBank.DrainSoFar = *d.Drain
			resp.EnergyBank.Components = nil
			// Capacity is the recorded morning level only while neither the
			// bank nor the capacity was clamped; the macro returns nil otherwise.
			resp.EnergyBank.MorningLevel = d.MorningLevel
			resp.EnergyBank.FillPct = d.FillPct
			if d.Band != nil {
				resp.EnergyBank.DisplayBand = *d.Band
			}
			restore := snap.RestoreDelta
			resp.EnergyBank.RestoreDelta, resp.EnergyBank.SnapshotComponents = &restore, snap.Components
			// v2.2 stress flags: surface the §4.3 set (acute_stress,
			// sustained_load, calibration_warmup, stale_stress) plus the
			// v2.0 imputed_* set from the snapshot. The energy_bank_v3 macro
			// merges today's StressFlags into BankResult.Flags before the
			// snapshot is written, so snap.Flags is the authoritative
			// "today's flags" carrier — read it here instead of going
			// back to daily_scores.stress_flags.
			resp.EnergyBank.Flags = currentStressFlags(snap.Flags)
			// v1→v2 verdict cutover (PR #47): recompute ActionVerdict
			// and VerdictReason against the v2 bank using personal
			// percentile bands instead of v1's hardcoded
			// readiness-scale thresholds. The v1 path was degenerate
			// in production — its current=readiness−drain calculation
			// almost always landed below the 25-cutoff, producing
			// "rest" on every day regardless of actual recovery state.
			//
			// The verdict is the stored grid_daily_verdict row of the day,
			// which carries its own bands. Only without that row are the
			// personal bands derived from the snapshot history
			// (ComputeUserVerdictBands); a failed read falls back to the
			// documented defaults rather than failing the briefing.
			needGuidance = true
		}
	}
	endSnapshot()

	// Check-in and illness classification (illness lane).
	illnessReads, err := illnessLane.result()
	resp.SubjectiveCheckin = illnessReads.checkin
	if err != nil {
		return nil, err
	}
	resp.IllnessSuspicion = illnessReads.suspicion
	if needGuidance {
		endGuidance := timings.Track("energy_guidance")
		bandsDate := *lastDate
		err := s.applySnapshotGuidanceLazy(ctx, resp, func() health.VerdictBands {
			bandsCtx, cancelBands := queryCtx()
			defer cancelBands()
			bands, bandsErr := s.ComputeUserVerdictBandsThrough(bandsCtx, bandsDate)
			if bandsErr != nil {
				log.Printf("[ENERGY_V2] compute verdict bands (date=%s): %v — falling back to defaults", bandsDate, bandsErr)
				return s.defaultVerdictBands()
			}
			return bands
		}, health.GetStrings(lang))
		endGuidance()
		if err != nil {
			return nil, err
		}
	}
	ls := health.GetStrings(lang)
	endToday := timings.Track("today_guidance")
	defer func() { endToday() }()
	if err := s.resolveBriefingGuidance(ctx, resp, heldFlags, lang, ls); err != nil {
		return nil, err
	}
	if resp.TodayGuidance != nil {
		var updatedAt *time.Time
		updatedCtx, cancelUpdated := queryCtx()
		err := s.pool.QueryRow(updatedCtx, `
			SELECT MAX(processed_at)
			FROM health_records
			WHERE processing_status = 'complete'
			  AND processed_at IS NOT NULL
		`).Scan(&updatedAt)
		cancelUpdated()
		if err != nil {
			log.Printf("[DASHBOARD_GUIDANCE] updated_at read: %v", err)
		} else if updatedAt != nil {
			resp.TodayGuidance.UpdatedAt = updatedAt
		}
	}

	endToday()
	endToday = func() {}
	endContext := timings.Track("context_annotations")
	if IsContextCaveatsEnabled(s) {
		if annotations, aerr := s.GetRecentContextAnnotationsThroughDate(*lastDate, 3); aerr == nil {
			for _, a := range annotations {
				resp.ContextAnnotations = append(resp.ContextAnnotations, health.ContextAnnotationSummary{
					Date:           a.Date,
					DetectedReason: a.DetectedReason,
					Category:       a.Category,
					SleepHours:     a.SleepHours,
					BaselineAvg:    a.BaselineAvg,
					ZScore:         a.ZScore,
				})
			}
		} else {
			log.Printf("context annotations: %v", aerr)
		}
	}

	endContext()
	endSources := timings.Track("sleep_sources")
	// Attach per-source sleep breakdown for the most recent night.
	// Query hourly_metrics (indexed by hour) instead of metric_points.
	if sleep != nil && sleep.blocks[*lastDate] != nil {
		attachRolloutSleepSource(resp, *lastDate, sleep.blocks[*lastDate])
	}
	if resp.Sleep != nil && (sleep == nil || sleep.blocks[*lastDate] == nil) {
		if in := storedInputsFrom(ctx, *lastDate); in != nil {
			// Stage 6v: the breakdown the grid pass stored for the date.
			resp.Sleep.Sources = in.sleepSources
		} else if sources, err := s.sleepSourcesOnDate(ctx, *lastDate); err != nil {
			// Do not publish a partial per-source breakdown.
			log.Printf("getHealthBriefing sleep sources: %v", err)
		} else {
			resp.Sleep.Sources = sources
		}
	}

	// Surface server-localized labels for the enum fields iOS / other
	// non-template consumers would otherwise mirror in their own i18n
	// tables (issue #83). Called last so labels reflect the final
	// values — section statuses are settled by ComputeBriefing, verdict
	// + flags by the v2 override block above.
	endSources()
	health.EnrichLabels(resp, health.GetStrings(lang))
	// This is deliberately last: the daily decision is the canonical action
	// contract for every client and must reflect the final v2 verdict, illness
	// cap and localized labels rather than an intermediate scoring result.
	endDecision := timings.Track("daily_decision")
	resp.DailyDecision, err = s.liveDailyDecision(ctx, *lastDate, resp)
	endDecision()
	if err != nil {
		return nil, err
	}
	resp.ReadinessProvenance = briefingReadinessProvenance(projectionSource, projection, resp)
	endExplanation := timings.Track("readiness_explanation")
	s.attachReadinessExplanation(ctx, resp, data, projectionSource)
	endExplanation()
	// Last: the computations above keep the legacy strain/stress inputs; only
	// the presented EnergyBank.Strain / Stress take the grid values.
	endGrid := timings.Track("grid_day_signals")
	s.attachBriefingDaySignals(ctx, resp)
	endGrid()

	return resp, nil
}

// briefingAuxReads are the briefing reads that need only the briefing date.
type briefingAuxReads struct {
	stepsToday, activeEnergyToday float64
	sri                           float64
	sriNights                     int
	sriOK                         bool
}

func (s *DB) briefingAuxReads(timings *StageTimings, date string, withSRI bool, in *storedInputs) briefingAuxReads {
	var out briefingAuxReads
	// Intraday partial-day sums for the AI evidence and the personal insight.
	// Source-deduplicated via MAX-per-hour across devices (same pattern as
	// SumMetrics dedup documented in SCORING.md). The Energy strain is the grid
	// load (grid rule 6), so the 28-day means are not read here.
	end := timings.Track("energy_load")
	if in != nil {
		out.stepsToday, out.activeEnergyToday = in.stepsToday(), in.activeEnergyToday
	} else {
		out.stepsToday = s.intradayPartialSum(date, "step_count")
		out.activeEnergyToday = s.intradayPartialSum(date, "active_energy")
	}
	end()
	// Sleep Regularity Index (Phillips & Czeisler 2017) over a 14-day rolling
	// window of minute-level sleep state, stored per date by the grid pass
	// (grid rule 6, grid_daily_sleep). Before the pass wrote today's row it is
	// computed without writing anything. ok=false when
	// the user has fewer than 7 calendar days of per-segment sleep data
	// (HAE midnight-summary nights cannot drive this — only iOS pushes can).
	// scoreSleep falls back to the legacy stddev display in that case.
	if withSRI {
		end := timings.Track("sri")
		out.sri, out.sriNights, out.sriOK = s.briefingSRI(date)
		end()
	}
	return out
}

// briefingIllnessReads are the check-in and the illness classification of the
// briefing date.
type briefingIllnessReads struct {
	checkin   *health.SubjectiveCheckinSummary
	suspicion *health.IllnessSuspicion
}

func (s *DB) briefingIllnessReads(ctx context.Context, timings *StageTimings, date string, sleep *rolloutBriefingSleep, stored *storedMorning) (briefingIllnessReads, error) {
	var out briefingIllnessReads
	// Subjective check-in (one-tap). Only populated when a
	// row exists for the briefing date — nil otherwise. GetTodayCheckin
	// returns (nil, nil) on no-row, so the dashboard simply doesn't
	// render the confirmation line until the user answers.
	end := timings.Track("checkin")
	row, cerr := s.GetCanonicalTodayCheckin(date)
	end()
	if cerr == nil && row != nil {
		out.checkin = &health.SubjectiveCheckinSummary{
			Status: row.Status,
			Answer: row.Answer,
		}
	}
	if stored != nil {
		// The grid pass stored the illness signal of the date with its check-in.
		out.suspicion = stored.illness
		return out, nil
	}
	var night *illnessSleepNight
	if sleep != nil && sleep.blocks[date] != nil {
		night = &illnessSleepNight{Total: sleep.blocks[date].Total, Baseline: sleep.baseline}
	}
	end = timings.Track("illness")
	defer end()
	var err error
	out.suspicion, err = s.illnessForMorning(ctx, date, out.checkin, night)
	return out, err
}

// briefingReadinessProvenance names the origin of the displayed readiness
// score. It is "dbt" only when the published projection supplied the score and
// no later Go step (for example a headline cap) changed the displayed score,
// confidence or cap reason. Rollout briefings never call this and omit the field.
func briefingReadinessProvenance(source string, projection health.ReadinessProjection, resp *health.BriefingResponse) string {
	if source != ProvenanceDBT || resp == nil {
		return ProvenanceGo
	}
	if resp.ReadinessRawScore != projection.RawScore || resp.ReadinessDisplayScore != projection.DisplayScore ||
		resp.ReadinessConfidence != projection.Confidence || resp.ReadinessCapReason != projection.CapReason {
		return ProvenanceGo
	}
	return ProvenanceDBT
}

const (
	DefaultReadinessHistoryDays = 30
	MaxReadinessHistoryDays     = 365
)

// ReadinessHistoryDays applies the same supported window to all callers.
func ReadinessHistoryDays(days int) int {
	if days < 1 || days > MaxReadinessHistoryDays {
		return DefaultReadinessHistoryDays
	}
	return days
}

// GetReadinessHistory returns readiness scores for the last outputDays days.
func (s *DB) GetReadinessHistory(outputDays int) ([]health.ReadinessPoint, error) {
	return s.GetReadinessHistoryContext(context.Background(), outputDays)
}

func (s *DB) GetReadinessHistoryContext(ctx context.Context, outputDays int) ([]health.ReadinessPoint, error) {
	pts, _, err := s.GetReadinessHistoryWithProvenance(ctx, outputDays)
	return pts, err
}

// GetReadinessHistoryWithProvenance also reports the path that answered:
// "go" for the served sleep path, "dbt" when published decisions answered the
// computed history, and "" when a cached Go-side history answered (its origin is
// not recorded with the cache).
//
// Dates without a score (formula 4: fewer than two components) are not served.
func (s *DB) GetReadinessHistoryWithProvenance(ctx context.Context, outputDays int) ([]health.ReadinessPoint, string, error) {
	pts, source, err := s.readinessHistoryWithNoScore(ctx, outputDays)
	if err != nil || pts == nil {
		return pts, source, err
	}
	return health.ScoredReadinessPoints(pts), source, nil
}

// readinessHistoryWithNoScore is the history including the dates without a score.
func (s *DB) readinessHistoryWithNoScore(ctx context.Context, outputDays int) ([]health.ReadinessPoint, string, error) {
	timings := StageTimingsFrom(ctx)
	outputDays = ReadinessHistoryDays(outputDays)
	// Active histories use the live formula for each date. Bound the time
	// spent on that snapshot and reserve the tenant pool for sync and reads.
	activeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out []health.ReadinessPoint
	held := false
	defer func() {
		if held {
			s.sleepReadinessHistoryMu.Unlock()
		}
	}()
	endRollout := timings.Track("readiness_history_rollout")
	handled, err := s.withActiveSleepRollout(activeCtx, func(unit *DB, publication SleepRolloutPublication) error {
		held = s.sleepReadinessHistoryMu.TryLock()
		if !held {
			return ErrReadinessHistoryBusy
		}
		defer timings.Track("readiness_history_rebuild")()
		var readErr error
		out, readErr = unit.servedSleepReadinessHistory(activeCtx, publication, outputDays)
		return readErr
	})
	endRollout()
	if err != nil {
		return nil, "", err
	}
	if handled {
		return out, ProvenanceGo, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	endCache := timings.Track("readiness_history_cache")
	cached, err := s.readinessFromCache(outputDays)
	recent := err == nil && s.isCacheRecent(cached)
	endCache()
	if recent {
		fillReadinessBands(cached)
		return cached, "", nil
	}
	endRebuild := timings.Track("readiness_history_rebuild")
	pts, source, err := s.computeReadinessHistorySource(ctx, outputDays)
	endRebuild()
	if err != nil {
		return nil, "", err
	}
	// Fill the bands first: the save goroutine reads pts while this goroutine
	// would otherwise still be writing the Band field of the same slice.
	fillReadinessBands(pts)
	if s.profileGraphSchema == "" {
		go s.saveReadinessScores(pts)
	}
	return pts, source, nil
}

// fillReadinessBands populates the Band field for every point using
// the same threshold logic the briefing path uses. Cheap (one switch
// per point) and means /api/readiness-history carries the same
// canonical band as /api/health-briefing, so clients (iOS especially)
// don't have to maintain a parallel band-from-score mapping for the
// sparkline path. See issue #83 item #4.
func fillReadinessBands(pts []health.ReadinessPoint) {
	for i := range pts {
		pts[i].Band = ""
		if !pts[i].NoScore {
			pts[i].Band = health.ReadinessBand(pts[i].Score)
		}
	}
}

// computeReadinessHistory is the raw sliding-window computation (no caching).
// For each output day D it uses HRV/RHR/sleep data from D-29..D
// (most-recent-first) and evaluates the shared dbt score for all dates in one query.
// computeReadinessHistory is the background recompute (correction repair, score backfill). A repair
// that reaches years back runs the night macro over the whole range, which takes about a minute on a
// long history, so it gets the long deadline; the request path keeps the 30-second one.
func (s *DB) computeReadinessHistory(outputDays int) ([]health.ReadinessPoint, error) {
	ctx, cancel := longCtx()
	defer cancel()
	pts, _, err := s.computeReadinessHistoryWithin(ctx, outputDays)
	return pts, err
}

func (s *DB) computeReadinessHistorySource(parent context.Context, outputDays int) ([]health.ReadinessPoint, string, error) {
	ctx, cancel := queryCtxFrom(parent)
	defer cancel()
	return s.computeReadinessHistoryWithin(ctx, outputDays)
}

func (s *DB) computeReadinessHistoryWithin(ctx context.Context, outputDays int) ([]health.ReadinessPoint, string, error) {

	// Determine the latest date from data (not server time) to avoid TZ mismatch.
	var lastDate *string
	if err := s.pool.QueryRow(ctx, `SELECT SUBSTRING(date,1,10) FROM metric_points ORDER BY SUBSTRING(date,1,10) DESC LIMIT 1`).Scan(&lastDate); err != nil {
		return nil, "", err
	}
	if lastDate == nil {
		return nil, "", fmt.Errorf("no metric data found")
	}
	return s.computeReadinessHistoryAtSource(ctx, outputDays, *lastDate)
}

// computeReadinessHistoryAt retains calendar lookback semantics while allowing
// maintenance to compute one historical output date with a bounded query.
func (s *DB) computeReadinessHistoryAt(ctx context.Context, outputDays int, lastDate string) ([]health.ReadinessPoint, error) {
	pts, _, err := s.computeReadinessHistoryAtSource(ctx, outputDays, lastDate)
	return pts, err
}

// readinessHistoryWindowDays is the calendar lookback each readiness history
// point scores over (the anchor day and the 29 before it).
const readinessHistoryWindowDays = 30

// readinessSourceMaps reads the per-day HRV, resting HR and sleep series that
// feed the readiness score for the inclusive range [fromDate, lastDate]. It is
// shared by the single-date history path and the maintenance range path so both
// read exactly the same rows.
func (s *DB) readinessSourceMaps(ctx context.Context, fromDate, lastDate string) (hrvMap, rhrMap, sleepMap map[string]float64, err error) {
	fetch := func(metric, agg string, isSleep bool) (map[string]float64, error) {
		var pgxRows pgx.Rows
		var err error
		if isSleep {
			// Pick best source per day via shared helper (Apple Watch > RingConn
			// with MIN > 1h-gated cross-validation).
			r, e := s.pool.Query(ctx, `
				SELECT d, `+sleepCrossValidationPickExpr("source_sum")+` AS val
				FROM (
				    SELECT SUBSTRING(date,1,10) AS d, source, SUM(qty ORDER BY qty) AS source_sum
				    FROM metric_points
				    WHERE metric_name = $1
				      AND qty > 0
				      AND quality = 'ok'
				      AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3
				    GROUP BY SUBSTRING(date,1,10), source
				) sub
				GROUP BY d`,
				metric, fromDate, lastDate)
			pgxRows = r
			err = e
		} else {
			r, e := s.pool.Query(ctx, `
				SELECT SUBSTRING(date,1,10), `+agg+`(qty ORDER BY qty)
				FROM metric_points
				WHERE metric_name = $1
				  AND qty > 0
				  AND quality = 'ok'
				  AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3
				GROUP BY SUBSTRING(date,1,10)`,
				metric, fromDate, lastDate)
			pgxRows = r
			err = e
		}
		if err != nil {
			return nil, err
		}
		defer pgxRows.Close()
		m := make(map[string]float64)
		for pgxRows.Next() {
			var d string
			var v float64
			if err := pgxRows.Scan(&d, &v); err != nil {
				return nil, err
			}
			m[d] = v
		}
		return m, pgxRows.Err()
	}

	if hrvMap, err = fetch("heart_rate_variability", "AVG", false); err != nil {
		return nil, nil, nil, err
	}
	if rhrMap, err = fetch("resting_heart_rate", "AVG", false); err != nil {
		return nil, nil, nil, err
	}
	if sleepMap, err = fetch("sleep_total", "SUM", true); err != nil {
		return nil, nil, nil, err
	}
	return hrvMap, rhrMap, sleepMap, nil
}

func (s *DB) computeReadinessHistoryAtSource(ctx context.Context, outputDays int, lastDate string) ([]health.ReadinessPoint, string, error) {
	window := readinessHistoryWindowDays
	total := outputDays + window
	fromDate := subtractDays(lastDate, total)

	// The sleep series is a day series; heart rate and HRV are night values of formula 5,
	// read for the whole range in one pass.
	hrvMap, rhrMap, sleepMap, err := s.readinessSourceMaps(ctx, fromDate, lastDate)
	if err != nil {
		return nil, "", err
	}
	var nights map[string]*readinessNightRow
	if !readinessNightWindowDisabled {
		if nights, err = s.readinessNights(ctx, fromDate, lastDate); err != nil {
			return nil, "", err
		}
	}
	inputs := readinessHistoryInputsWithin(outputDays, fromDate, lastDate, hrvMap, rhrMap, sleepMap, nights)
	endScore := StageTimingsFrom(ctx).Track("readiness_history_score")
	scores, source, err := s.readReadinessScoresSource(ctx, "history", inputs)
	endScore()
	if err != nil {
		return nil, "", err
	}
	out := make([]health.ReadinessPoint, 0, len(inputs))
	for i, p := range scores {
		out = append(out, health.ReadinessPoint{Date: inputs[i].Date, Score: p.RawScore, NoScore: !p.HasScore()})
	}
	return out, source, nil
}

// readinessHistoryInputsWithin builds the history inputs of the last outputDays data dates up to lastDate from
// series read over [fromDate, lastDate]. The day maps may cover a wider range (one read for a whole maintenance
// span): entries outside [fromDate, lastDate] are ignored. nights must be read over exactly [fromDate, lastDate]:
// readiness_night_vitals_v1 bounds its stage rows by the read's own episodes, so a wider read can differ.
func readinessHistoryInputsWithin(outputDays int, fromDate, lastDate string, hrvMap, rhrMap, sleepMap map[string]float64, nights map[string]*readinessNightRow) []readinessScoreInput {
	clip := func(m map[string]float64) map[string]float64 {
		out := make(map[string]float64, len(m))
		for d, v := range m {
			if d >= fromDate && d <= lastDate {
				out[d] = v
			}
		}
		return out
	}
	hrvMap, rhrMap, sleepMap = clip(hrvMap), clip(rhrMap), clip(sleepMap)
	if readinessNightWindowDisabled {
		set := map[string]bool{}
		for _, m := range []map[string]float64{hrvMap, rhrMap, sleepMap} {
			for d := range m {
				set[d] = true
			}
		}
		allDates := make([]string, 0, len(set))
		for d := range set {
			allDates = append(allDates, d)
		}
		sort.Strings(allDates)
		if len(allDates) > outputDays {
			allDates = allDates[len(allDates)-outputDays:]
		}
		return legacyReadinessHistoryInputs(allDates, hrvMap, rhrMap, sleepMap)
	}
	clipped := make(map[string]*readinessNightRow, len(nights))
	for d, n := range nights {
		if d >= fromDate && d <= lastDate {
			clipped[d] = n
		}
	}
	// Build a sorted list of all days we have any data for, then score the last outputDays of them.
	allDates := readinessNightDataDates(sleepMap, clipped, "", lastDate)
	if len(allDates) > outputDays {
		allDates = allDates[len(allDates)-outputDays:]
	}
	return readinessHistoryInputs(allDates, sleepMap, clipped)
}

// readinessNightDataDates lists, ascending, the dates in [from, through] (an empty from is open) that
// have a sleep value or a night heart rate or HRV: the days a history score is computed for.
func readinessNightDataDates(sleepMap map[string]float64, nights map[string]*readinessNightRow, from, through string) []string {
	set := map[string]bool{}
	for d := range sleepMap {
		set[d] = true
	}
	for d, n := range nights {
		if n.HR != nil || n.HRV != nil || n.Sleep != nil {
			set[d] = true
		}
	}
	dates := make([]string, 0, len(set))
	for d := range set {
		if d >= from && d <= through {
			dates = append(dates, d)
		}
	}
	sort.Strings(dates)
	return dates
}

// readinessHistoryInputs assembles the history-reader input (formula 5) of every date: the
// calendar-aligned sleep series and the night series of heart rate and HRV. It is the single
// assembly shared by the readiness history chart, cache maintenance and the explanation comparisons.
func readinessHistoryInputs(dates []string, sleepMap map[string]float64, nights map[string]*readinessNightRow) []readinessScoreInput {
	window := readinessHistoryWindowDays
	inputs := make([]readinessScoreInput, 0, len(dates))
	for _, d := range dates {
		inputs = append(inputs, nightInputFor(readinessScoreInput{Date: d,
			Sleep: calendarAlignedValues(sleepMap, d, window)}, nights))
	}
	return inputs
}

// calendarAlignedValues never promotes an older observation into the anchor
// day's "today" slot. When the anchor is missing, the metric contributes no
// readiness component for that day instead of silently recycling yesterday.
func calendarAlignedValues(values map[string]float64, anchor string, window int) []float64 {
	if _, ok := values[anchor]; !ok {
		return nil
	}
	from := subtractDays(anchor, window-1)
	type dateval struct {
		date  string
		value float64
	}
	pairs := make([]dateval, 0, window)
	for date, value := range values {
		if date >= from && date <= anchor {
			pairs = append(pairs, dateval{date: date, value: value})
		}
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].date > pairs[j].date })
	out := make([]float64, len(pairs))
	for n, pair := range pairs {
		out[n] = pair.value
	}
	return out
}

// fetchDailyMetric reads a single metric's daily values from metric_points.
// Used for metrics not stored in daily_scores (e.g. wrist_temperature).
// supplementWristTemp fills wrist_temperature, which daily_scores does not
// carry, for alert detection. The dated rows need the values too: the aligned
// alert window reads Daily whenever dated rows exist and ignores the
// compacted slice.
func (s *DB) supplementWristTemp(data *health.RawMetrics, lastDate string) {
	s.supplementWristTempFrom(data, lastDate, nil)
}

// supplementWristTempFrom is supplementWristTemp with the stored inputs of the
// date (stage 6v) in place of the raw read when in is not nil.
func (s *DB) supplementWristTempFrom(data *health.RawMetrics, lastDate string, in *storedInputs) {
	if data == nil || len(data.WristTemp) != 0 {
		return
	}
	var dated []datedDailyValue
	if in != nil {
		dated = in.wrist
	} else {
		dated = s.fetchDailyMetricByDate("wrist_temperature", lastDate, 30, "AVG")
	}
	byDate := make(map[string]float64, len(dated))
	data.WristTemp = make([]float64, 0, len(dated))
	for _, p := range dated {
		data.WristTemp = append(data.WristTemp, p.val)
		byDate[p.date] = p.val
	}
	for i := range data.Daily {
		if data.Daily[i].WristTemp == nil {
			if v, ok := byDate[data.Daily[i].Date]; ok {
				value := v
				data.Daily[i].WristTemp = &value
			}
		}
	}
}

type datedDailyValue struct {
	date string
	val  float64
}

// fetchDailyMetricByDate is fetchDailyMetric with each value's local date,
// newest first.
func (s *DB) fetchDailyMetricByDate(metric, lastDate string, days int, agg string) []datedDailyValue {
	ctx, cancel := queryCtx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT SUBSTRING(date,1,10), `+agg+`(qty)
		FROM metric_points
		WHERE metric_name = $1 AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3 AND qty > 0 AND quality = 'ok'
		GROUP BY SUBSTRING(date,1,10)
		ORDER BY SUBSTRING(date,1,10) DESC
		LIMIT $4`,
		metric, subtractDays(lastDate, days), lastDate, days)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var vals []datedDailyValue
	for rows.Next() {
		var v datedDailyValue
		if err := rows.Scan(&v.date, &v.val); err == nil {
			vals = append(vals, v)
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("fetchDailyMetricByDate %s: %v", metric, err)
		return nil
	}
	return vals
}

func (s *DB) fetchDailyMetric(metric, lastDate string, days int, agg string) []float64 {
	ctx, cancel := queryCtx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT `+agg+`(qty)
		FROM metric_points
		WHERE metric_name = $1 AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3 AND qty > 0 AND quality = 'ok'
		GROUP BY SUBSTRING(date,1,10)
		ORDER BY SUBSTRING(date,1,10) DESC
		LIMIT $4`,
		metric, subtractDays(lastDate, days), lastDate, days)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var vals []float64
	for rows.Next() {
		var v float64
		if err := rows.Scan(&v); err == nil {
			vals = append(vals, v)
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("fetchDailyMetric %s: %v", metric, err)
		return nil
	}
	return vals
}

// dayRow mirrors the daily_scores column set, used for fresh-day override.
type dayRow struct {
	hrv, rhr, slp, deep, rem, core, unspecified, awake *float64
	steps, cal, ex, spo2, vo2, resp                    *float64
	hrvN, rhrN, respN, spo2N                           int
}

// freshDayFromRaw reads today's values directly from metric_points (always
// up-to-date, unlike hourly_metrics which may be stale after cache invalidation).
// Uses smart combine for SUM metrics (pipe-source aware dedup).
func (s *DB) freshDayFromRaw(date string) *dayRow {
	ctx, cancel := queryCtx()
	defer cancel()
	r := &dayRow{}
	specs := freshDaySpecs(r)
	anyFound := false
	for _, sp := range specs {
		var val float64
		var err error
		if sp.metric == "step_count" {
			err = s.pool.QueryRow(ctx, "select source_total from ("+stepsOnDateQuery+") totals", date).Scan(&val)
		} else if sp.isSum {
			err = s.pool.QueryRow(ctx, freshSumSQL(sp.metric, "$2"), sp.metric, date).Scan(&val)
		} else {
			var n int
			err = s.pool.QueryRow(ctx, `
				SELECT COALESCE(AVG(qty), 0), COUNT(*)
				FROM metric_points
				WHERE metric_name=$1 AND SUBSTRING(date,1,10)=$2 AND qty > 0 AND quality = 'ok'`,
				sp.metric, date).Scan(&val, &n)
			if sp.count != nil {
				*sp.count = n
			}
		}
		if err == nil && sp.set(val) {
			anyFound = true
		}
	}
	if !anyFound {
		return nil
	}
	return r
}

// freshDaySpec is one value of the fresh day: its metric, where it goes and
// how the raw points combine.
type freshDaySpec struct {
	metric string
	dest   **float64
	isSum  bool
	count  *int
}

// set stores val as the spec's value and reports whether it counts as found:
// a positive value, or zero steps.
func (sp freshDaySpec) set(val float64) bool {
	if val > 0 || sp.metric == "step_count" && val == 0 {
		v := val
		*sp.dest = &v
		return true
	}
	return false
}

// freshSumSQL is the preferred-source sum of metric on the date day (a SQL
// expression): per source, then picked across sources. Over a range,
// freshRangeSumSQL runs this same per-date statement once per date, so each
// date's per-source sums add their points in the order of its own read (REAL
// sums depend on that order).
func freshSumSQL(metric, day string) string {
	return fmt.Sprintf(`
				WITH source_totals AS (
					SELECT source, SUM(qty) AS source_total
					FROM metric_points
					WHERE metric_name=$1 AND SUBSTRING(date,1,10)=%s AND qty > 0 AND quality = 'ok' %s
					GROUP BY source
				) `, day, sleepDedupClause(metric)) + preferredSourceForMetric(metric)
}

// freshRangeSumSQL is freshSumSQL of every date of $2..$3 that has a point.
func freshRangeSumSQL(metric string) string {
	return `SELECT days.d, (` + freshSumSQL(metric, "days.d") + `)
		FROM (SELECT DISTINCT SUBSTRING(date,1,10) AS d FROM metric_points
			WHERE metric_name=$1 AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3 AND qty > 0 AND quality = 'ok') days`
}

func freshDaySpecs(r *dayRow) []freshDaySpec {
	return []freshDaySpec{
		{"heart_rate_variability", &r.hrv, false, &r.hrvN},
		{"resting_heart_rate", &r.rhr, false, &r.rhrN},
		{"sleep_total", &r.slp, true, nil},
		{"sleep_deep", &r.deep, true, nil},
		{"sleep_rem", &r.rem, true, nil},
		{"sleep_core", &r.core, true, nil},
		{"sleep_unspecified", &r.unspecified, true, nil},
		{"sleep_awake", &r.awake, true, nil},
		{"step_count", &r.steps, true, nil},
		{"active_energy", &r.cal, true, nil},
		{"apple_exercise_time", &r.ex, true, nil},
		{"blood_oxygen_saturation", &r.spo2, false, &r.spo2N},
		{"vo2_max", &r.vo2, false, nil},
		{"respiratory_rate", &r.resp, false, &r.respN},
	}
}

// coalesce returns the first non-nil pointer, or nil if both are nil.
func coalesce(a, b *float64) *float64 {
	if a != nil {
		return a
	}
	return b
}

func subtractDays(dateStr string, days int) string {
	t, err := time.Parse("2006-01-02", dateStr)
	if err != nil {
		return dateStr
	}
	return t.AddDate(0, 0, -days).Format("2006-01-02")
}

// briefingSRI reads the stored SRI of date. A date without a row (today before
// the first grid pass of the day) computes today's value without a receipt.
func (s *DB) briefingSRI(date string) (float64, int, bool) {
	ctx, cancel := queryCtx()
	defer cancel()
	var exists bool
	if err := s.pool.QueryRow(ctx, `select exists(select from grid_daily_sleep where date = $1)`, date).Scan(&exists); err == nil && exists {
		sri, nights, ok, err := s.StoredSleepRegularity(ctx, date)
		if err == nil {
			return sri, nights, ok
		}
	}
	if date != s.TodayContext(ctx) {
		return 0, 0, false
	}
	return s.computeSRIAtMode(gridSRIWindowDays, time.Now(), false)
}

// sleepSourcesOnDate is the per-source sleep breakdown of date from the hourly
// cache, largest total first; sources without sleep are left out.
func (s *DB) sleepSourcesOnDate(ctx context.Context, date string) ([]health.SleepSourceSummary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT source,
			SUM(CASE WHEN metric_name='sleep_total'       THEN avg_val ELSE 0 END),
			SUM(CASE WHEN metric_name='sleep_deep'        THEN avg_val ELSE 0 END),
			SUM(CASE WHEN metric_name='sleep_rem'         THEN avg_val ELSE 0 END),
			SUM(CASE WHEN metric_name='sleep_core'        THEN avg_val ELSE 0 END),
			SUM(CASE WHEN metric_name='sleep_unspecified' THEN avg_val ELSE 0 END),
			SUM(CASE WHEN metric_name='sleep_awake'       THEN avg_val ELSE 0 END)
		FROM hourly_metrics
		WHERE metric_name IN ('sleep_total','sleep_deep','sleep_rem','sleep_core','sleep_unspecified','sleep_awake')
		  AND SUBSTRING(hour,1,10) = $1
		GROUP BY source
		ORDER BY SUM(CASE WHEN metric_name='sleep_total' THEN avg_val ELSE 0 END) DESC`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []health.SleepSourceSummary
	for rows.Next() {
		var ss health.SleepSourceSummary
		if err := rows.Scan(&ss.Source, &ss.Total, &ss.Deep, &ss.REM, &ss.Core, &ss.Unspecified, &ss.Awake); err == nil && ss.Total > 0 {
			out = append(out, ss)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
