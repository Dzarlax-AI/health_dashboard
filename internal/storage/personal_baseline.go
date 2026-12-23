package storage

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"strconv"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// BaselineChannel names the autonomic metric whose personal baseline
// the v2.2 stress methodology asks for. Per STRESS_MEASUREMENT.md
// §4.1 the per-channel baselines are computed independently — a low
// HRV sample count, for example, must not gate out the HR baseline.
type BaselineChannel string

const (
	// ChannelHRAwake — per-hour medians of 5-minute HR bucket medians for the
	// covered hours inside each prior day's own awake_window over the
	// rolling 30-day window. This is the same estimator and the same
	// window resolver (WakeTimeForDate + resolveAwakeBounds) as the
	// §4.4 hour_hr series it is compared against, so sleep hours and
	// postural spikes never enter the baseline.
	ChannelHRAwake BaselineChannel = "hr_awake"

	// ChannelHROvernight — median daily_scores.baseline_hr_overnight
	// (the column added in PR-2 / commit 459ee19) over the window.
	// Feeds the §4.5 channel-2 RHR-shift validation residual.
	ChannelHROvernight BaselineChannel = "hr_overnight"

	// ChannelHRV — median heart_rate_variability from metric_points,
	// filtered to overnight samples (cross-referenced against
	// sleep_analysis when available; falls through to whole-night
	// median otherwise per §4.1 caveat).
	ChannelHRV BaselineChannel = "hrv"

	// ChannelResp — median respiratory_rate from metric_points.
	ChannelResp BaselineChannel = "resp"

	// ChannelTemp — median wrist_temperature from metric_points.
	// Gated: requires ≥14 samples per §4.1 — the wrist sensor is
	// Apple Watch S8+ only and stale-overnight data accumulates
	// slowly, so a thin baseline (≤ ~2 weeks of nightly readings)
	// produces wild SDs that mis-calibrate the illness_signature
	// flag.
	ChannelTemp BaselineChannel = "temp"
)

// CalibrationState reflects how trustworthy the baseline is per the
// §4.1 state machine. Callers MUST respect this — using a
// `cold`-state baseline as a real baseline produces noise-driven
// z-scores that look like stress.
type CalibrationState string

const (
	// CalibrationCold — fewer than 3 valid samples in the 30-day
	// window. PersonalBaseline returns the zero value and ok=false;
	// downstream stress-flag computation must skip this channel for
	// the day.
	CalibrationCold CalibrationState = "cold"

	// CalibrationWarmup — 3-7 samples. PersonalBaseline returns the
	// median + SD, but the consumer should attach a
	// `calibration:warmup` flag so the briefing layer can soften
	// the verdict narrative (the baseline is noisy until ≥7 samples
	// accumulate).
	CalibrationWarmup CalibrationState = "warmup"

	// CalibrationSteady — ≥7 samples AND newest sample ≤14 days
	// old. Full-strength baseline; no calibration flag needed.
	CalibrationSteady CalibrationState = "steady"
)

// PersonalBaselineResult is the §4.1 baseline tuple — same shape
// `ENERGY_BANK.md`'s RHR baseline state machine produces. The MAD-
// based SD is robust to the 1-2 outlier samples that show up on
// post-illness recovery / heavy alcohol nights without manual
// trimming.
type PersonalBaselineResult struct {
	Median      float64
	MADSD       float64
	SampleCount int
	NewestAge   time.Duration
	State       CalibrationState
}

// SD floors per channel — minimum spread imposed on the MAD-derived
// SD before z-score callers consume it. STRESS_MEASUREMENT.md §4.1
// motivates the HR floor: users with very stable daytime HR can
// have MAD-SD as low as 1.5-2 bpm, and without a floor a routinely-
// busier-than-usual day reads as z≈2.5 = "false anomaly". Each
// channel gets its own floor sized for the natural day-to-day
// variation in that signal.
//
// Tunable from cohort data later (§6 Q6 — revisit in v2.5 once
// distributions across ≥3 users are known). For now these are
// best-effort defaults sized off domain knowledge.
const (
	SDFloorHR   = 3.0 // bpm — heart rate (awake or overnight)
	SDFloorHRV  = 5.0 // ms — RMSSD jitter dominates below this
	SDFloorResp = 0.5 // br/min — respiratory rate is tight, small floor OK
	SDFloorTemp = 0.1 // degC — wrist temp samples have ~0.1°C precision
)

// MinTempSamples is the per-channel sample-count override for wrist
// temperature. Apple Watch S8+ records temp only when worn during
// sleep (and only after ~5 nights of "calibration" on a fresh
// device), so a thin 14-sample minimum is significantly stricter
// than the global 3-sample warmup threshold. §4.1 step on the temp
// channel.
const MinTempSamples = 14

// PersonalBaseline computes the §4.1 rolling-30d personal baseline
// for the specified channel ending on `date`.
//
// Returns (result, ok). ok=false on:
//   - Hard DB error / unparseable date
//   - State = `cold` (fewer than 3 samples — caller must skip the
//     channel for that day)
//   - Wrist-temp channel with < MinTempSamples (tighter gate per
//     §4.1)
//
// `windowDays` defaults to 30 when <=0 — spec uses 30 throughout.
// `loc` must be the tenant's REPORT_TZ.
//
// Channel observations use the same dbt-owned statistics and calibration SQL as research reads.
func (s *DB) PersonalBaseline(
	date string,
	channel BaselineChannel,
	windowDays int,
	loc *time.Location,
) (PersonalBaselineResult, bool) {
	ctx, cancel := queryCtx()
	defer cancel()
	result, ok, err := s.PersonalBaselineContext(ctx, date, channel, windowDays, loc)
	s.noteSwallowedUnitError(err)
	return result, ok
}

// PersonalBaselineContext exposes query failures to bounded cache maintenance.
func (s *DB) PersonalBaselineContext(
	ctx context.Context,
	date string,
	channel BaselineChannel,
	windowDays int,
	loc *time.Location,
) (PersonalBaselineResult, bool, error) {
	type baselineOutcome struct {
		value    PersonalBaselineResult
		eligible bool
	}
	out, err := withDecisionJournal(ctx, s, func(db *DB, journal bool) (baselineOutcome, error) {
		result, ok, err := db.evaluatePersonalBaseline(ctx, date, channel, windowDays, loc, journal)
		return baselineOutcome{result, ok}, err
	})
	return out.value, out.eligible, err
}

func (s *DB) evaluatePersonalBaseline(ctx context.Context, date string, channel BaselineChannel, windowDays int, loc *time.Location, journal bool) (PersonalBaselineResult, bool, error) {
	if loc == nil {
		loc = time.UTC
	}
	if windowDays <= 0 {
		windowDays = 30
	}
	d, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return PersonalBaselineResult{}, false, err
	}
	// Per §4.1 the baseline is the rolling window ending BEFORE the
	// observation being scored, so the current day's (or night's) data
	// never leaks into its own baseline. Staleness is measured from the
	// local midnight that starts the anchor day for every channel.
	from, until := channelBaselineWindow(channel, d, windowDays, loc)
	asOf := d

	source, sourceArgs, err := s.baselineSource(ctx, channel, from, until, loc)
	if err != nil {
		return PersonalBaselineResult{}, false, err
	}
	if source == "" {
		return PersonalBaselineResult{State: CalibrationCold}, false, nil
	}
	if channel == ChannelHRAwake {
		// A grid pass reads each awake window once (stage 6d).
		starts, ends := sourceArgs[0].([]string), sourceArgs[1].([]string)
		if memo, memoArgs, ok, err := s.awakeBaselineFromWindows(ctx, starts, ends); err != nil {
			return PersonalBaselineResult{}, false, err
		} else if ok {
			source, sourceArgs = memo, memoArgs
		}
	}
	// Calculate the distribution on the tenant database. Only candidate raw
	// clocks cross the connection. Under the C collation, clocks of equal width
	// with the same explicit offset sort chronologically. Other forms are
	// parsed individually, preserving the Go adapter's nanosecond and
	// local-wall-clock semantics even for old or malformed point timestamps.
	query := `with source_samples(value, clock) as (` + source + `),
		samples as materialized (
			select value::float8, clock from source_samples
			where value > '-Infinity'::float8 and value < 'Infinity'::float8
		), stats as (` + dbtmetrics.PersonalBaselineStatsSQL + `),
		clock_candidates as (
			select max(clock collate "C") as clock from samples
			group by case
				when clock ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2} ([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.][0-9]+)? [+-][0-9]{4}$'
				     and pg_input_is_valid(clock, 'timestamp with time zone')
				then right(clock, 5) || ':' || length(clock)::text
				else clock end
		)
		select sample_count, median, sd, array(select clock from clock_candidates),
		       exists(select from source_samples where value is null)`
	var n int
	var median, sd *float64
	var clocks []string
	var nullValue bool
	var values json.RawMessage
	scan := []any{&n, &median, &sd, &clocks, &nullValue}
	if journal {
		query += `,
            (select coalesce(jsonb_agg(value order by value),'[]') from samples)`
		scan = append(scan, &values)
	}
	err = s.pool.QueryRow(ctx, query+" from stats", sourceArgs...).Scan(scan...)
	if err != nil {
		log.Printf("PersonalBaseline %s/%s: %v", date, channel, err)
		return PersonalBaselineResult{}, false, err
	}
	if nullValue {
		// Legacy point adapters scan into float64 and surface a NULL input as an error.
		return PersonalBaselineResult{}, false, errors.New("personal baseline: null sample value")
	}
	var newest time.Time
	for _, raw := range clocks {
		if ts := parseBaselineSampleTS(raw, loc); ts.After(newest) {
			newest = ts
		}
	}
	var ageNS *int64
	if !newest.IsZero() {
		ns := asOf.Sub(newest).Nanoseconds()
		ageNS = &ns
	}
	var result PersonalBaselineResult
	var eligible bool
	// This scalar projection consumes only the first statement's result. It
	// cannot observe another generation of samples if a sync arrives between calls.
	const inputs = `with summary(channel,sample_count,median,sd,age_ns) as (
		values ($1::text,$2::bigint,$3::float8,$4::float8,$5::bigint))`
	var retainedAge *int64
	sql := inputs + ", solved as (" + dbtmetrics.PersonalBaselineResultSQL + ")"
	args := []any{string(channel), n, median, sd, ageNS}
	if journal {
		args = append(args, date, loc.String(), windowDays, values)
		sql += `, decision_packets as (
          select 'personal_baseline'::text as metric,concat_ws('/',$6::text,$1::text,$8::int) as decision_key,
            1 as formula_version,jsonb_build_object('channel',$1::text,'anchor',$6::text,'zone',$7::text,
              'window_days',$8::int,'values',$9::jsonb,'age_ns',$5::bigint) as inputs,to_jsonb(b) as result from solved b
        )` + decisionJournalInsertSQL
	}
	err = s.pool.QueryRow(ctx, sql+" select * from solved", args...).Scan(&result.SampleCount, &retainedAge,
		&result.State, &eligible, &median, &sd)
	if err != nil {
		return PersonalBaselineResult{}, false, err
	}
	if retainedAge != nil {
		result.NewestAge = time.Duration(*retainedAge)
	}
	if eligible {
		result.Median, result.MADSD = *median, *sd
	}
	return result, eligible, nil
}

// percentileSorted returns the linear-interpolation percentile of a
// sorted slice. Same convention as PostgreSQL `percentile_cont`,
// so SQL-side and Go-side medians match exactly.
func percentileSorted(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	pos := p * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	return sorted[lo] + (pos-float64(lo))*(sorted[hi]-sorted[lo])
}

// fetchBaselineSamples pulls the channel-specific sample series for
// the window. Returns the raw values + the newest sample's
// timestamp (for the §4.1 14-day staleness check).
//
// Per-channel SQL:
//   - hr_awake: per-hour median of 5-minute HR bucket medians for covered
//     hours (≥ MinBucketsPerHour buckets) inside each day's awake
//     window — the same estimator as the §4.4 hour_hr series.
//   - hr_overnight: daily_scores.baseline_hr_overnight column (one
//     row per date).
//   - hrv / resp / temp: metric_points.qty filtered by metric_name
//     and quality='ok'.
func (s *DB) fetchBaselineSamples(
	channel BaselineChannel,
	from, until time.Time,
	loc *time.Location,
) ([]float64, time.Time, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.fetchBaselineSamplesContext(ctx, channel, from, until, loc)
}

func (s *DB) fetchBaselineSamplesContext(
	ctx context.Context,
	channel BaselineChannel,
	from, until time.Time,
	loc *time.Location,
) ([]float64, time.Time, error) {

	sql, args, err := s.baselineSource(ctx, channel, from, until, loc)
	if err != nil {
		return nil, time.Time{}, err
	}
	if sql == "" {
		return nil, time.Time{}, nil
	}
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rows.Close()

	var values []float64
	var newest time.Time
	for rows.Next() {
		var v float64
		var dateRaw string
		if err := rows.Scan(&v, &dateRaw); err != nil {
			return nil, time.Time{}, err
		}
		if !isFiniteFloat(v) {
			continue
		}
		values = append(values, v)
		ts := parseBaselineSampleTS(dateRaw, loc)
		if !ts.IsZero() && ts.After(newest) {
			newest = ts
		}
	}
	return values, newest, rows.Err()
}

// localClock returns the wall-clock instant `hour`:00 on the calendar day
// `days` after the calendar day of d, in loc. Calendar arithmetic (not
// fixed 24h/12h durations) keeps every boundary on the intended local wall
// clock across DST transitions: a "noon" boundary on a 23h or 25h day is
// still 12:00 local, and a "midnight" boundary is still the local day start.
func localClock(d time.Time, days, hour int, loc *time.Location) time.Time {
	d = d.In(loc)
	return time.Date(d.Year(), d.Month(), d.Day()+days, hour, 0, 0, 0, loc)
}

// nightAnchorHour splits nights for overnight channels: a night belongs
// to the day it ends on, and the observation window for day D is
// [D−1 12:00, D 12:00) local. Without it the calendar day D carries the
// tail of last night (00:00–09:00) plus the start of tonight
// (23:00–24:00), which belongs to D+1.
const nightAnchorHour = 12

// channelTodayWindow is the [from, until) window of the observation that
// a channel's baseline is compared against for anchor day d.
func channelTodayWindow(channel BaselineChannel, d time.Time, loc *time.Location) (time.Time, time.Time) {
	if channel == ChannelHRV {
		return localClock(d, -1, nightAnchorHour, loc), localClock(d, 0, nightAnchorHour, loc)
	}
	return localClock(d, 0, 0, loc), localClock(d, 1, 0, loc)
}

// channelBaselineWindow is the rolling [from, until) baseline window for
// anchor day d. It ends exactly where channelTodayWindow starts, so the
// observation never leaks into its own baseline and both windows share
// the same night/day split.
func channelBaselineWindow(channel BaselineChannel, d time.Time, windowDays int, loc *time.Location) (time.Time, time.Time) {
	if windowDays <= 0 {
		windowDays = 30
	}
	if channel == ChannelHRV {
		return localClock(d, -1-windowDays, nightAnchorHour, loc), localClock(d, -1, nightAnchorHour, loc)
	}
	return localClock(d, -windowDays, 0, loc), localClock(d, 0, 0, loc)
}

// baselineSource resolves the per-channel sample SQL and its arguments.
// hr_awake needs each day's awake window, which comes from the same
// WakeTimeForDate resolver as the hour_hr series it is compared against.
func (s *DB) baselineSource(ctx context.Context, channel BaselineChannel, from, until time.Time, loc *time.Location) (string, []any, error) {
	if loc == nil {
		loc = time.UTC
	}
	if channel != ChannelHRAwake {
		sql, fromKey, untilKey := baselineSampleSource(channel, from, until, loc)
		if sql == "" {
			return "", nil, nil
		}
		return sql, []any{fromKey, untilKey}, nil
	}
	const dateLayout = "2006-01-02 15:04:05 -0700"
	var starts, ends []string
	var days []time.Time
	for day := localClock(from, 0, 0, loc); day.Before(until); day = localClock(day, 1, 0, loc) {
		days = append(days, day)
	}
	// One batched wake-window read for the whole baseline window.
	wakes, err := s.WakeTimesForDatesContext(ctx, days, loc)
	if err != nil {
		return "", nil, err
	}
	for i, day := range days {
		start, end := resolveAwakeBounds(day, wakes[i].WakeHour, wakes[i].OnsetHour, loc)
		if !end.After(start) {
			continue
		}
		starts = append(starts, start.In(loc).Format(dateLayout))
		ends = append(ends, end.In(loc).Format(dateLayout))
	}
	return hrAwakeBaselineSQL, []any{starts, ends}, nil
}

// hrAwakeBaselineSQL mirrors HourlyHRSeriesForAwakeWindow's per-hour
// estimator: minute medians, their median per 5-minute bucket, the bucket
// values' median per hour, and the
// MinBucketsPerHour coverage rule that decides whether an hour is scored.
// Each sample's clock is its raw point date so staleness keeps using
// point timestamps.
//
// Samples are read per awake window through a correlated LATERAL subquery;
// OFFSET 0 keeps it from being flattened into one heart_rate scan. The
// planner still picks the inner path: on analyzed data it is an index range
// probe on (metric_name, date) with both window bounds in the index
// condition, which is where the speedup comes from.
// Overlapping windows can yield a point twice; ts_samples keeps one row per
// point id, so a bucket median counts each sample once and the output equals
// the EXISTS semi-join it replaces under the same collation.
var hrAwakeBaselineSQL = `
	WITH windows AS (
	    SELECT lo, hi FROM unnest($1::text[], $2::text[]) AS w(lo, hi)
	), ts_samples AS (
	    SELECT DISTINCT ON (p.id) p.date::timestamptz AS ts, p.qty, p.date AS clock
	      FROM windows w
	      CROSS JOIN LATERAL (
	        SELECT p.id, p.date, p.qty FROM metric_points p
	         WHERE p.metric_name = 'heart_rate'
	           AND p.date >= w.lo AND p.date < w.hi
	           AND p.quality = 'ok'
	           AND pg_input_is_valid(p.date, 'timestamp with time zone')
	        OFFSET 0) p
	), minute_cells AS (
	    SELECT date_trunc('minute', ts) AS minute,
	           percentile_cont(0.5) WITHIN GROUP (ORDER BY qty) AS minute_value,
	           MAX(clock COLLATE "C") AS clock
	      FROM ts_samples
	     GROUP BY 1
	), five_min AS (
	    SELECT date_trunc('hour', minute) AS hour_bucket,
	           date_trunc('hour', minute)
	               + (FLOOR(EXTRACT(MINUTE FROM minute) / 5) * INTERVAL '5 minutes') AS bucket5,
	           percentile_cont(0.5) WITHIN GROUP (ORDER BY minute_value) AS bucket_value,
	           MAX(clock COLLATE "C") AS clock
	      FROM minute_cells
	     GROUP BY 1, 2
	)
	SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY bucket_value) AS value,
	       MAX(clock COLLATE "C") AS clock
	  FROM five_min
	 GROUP BY hour_bucket
	HAVING COUNT(*) >= ` + strconv.Itoa(MinBucketsPerHour)

// baselineSampleSource returns the point-range SQL for the channels whose
// samples are selected by one [from, until) range. Boundaries are local
// wall-clock instants built with calendar arithmetic (see localClock);
// each key carries its own UTC offset, so a window spanning a DST change
// starts and ends on the intended local day boundaries.
func baselineSampleSource(channel BaselineChannel, from, until time.Time, loc *time.Location) (string, string, string) {
	const dateLayout = "2006-01-02 15:04:05 -0700"
	fromStr := from.In(loc).Format(dateLayout)
	untilStr := until.In(loc).Format(dateLayout)
	fromDay := from.In(loc).Format("2006-01-02")
	untilDay := until.In(loc).Format("2006-01-02")

	switch channel {
	case ChannelHROvernight:
		return `
			SELECT baseline_hr_overnight, date
			  FROM daily_scores
			 WHERE baseline_hr_overnight IS NOT NULL
			   AND date >= $1
			   AND date <  $2`, fromDay, untilDay
	case ChannelHRV:
		// Restrict to overnight samples per §4.1 caveat — Apple
		// reports HRV during Breathe sessions / post-exercise /
		// nocturnal, and the nocturnal subset is the cleanest
		// baseline. Heuristic: samples whose hour-of-day falls
		// between 23:00 and 09:00. Callers pass noon-to-noon windows
		// (channelTodayWindow / channelBaselineWindow), so each night
		// is counted once, on the day it ends.
		return `
			SELECT qty, date
			  FROM metric_points
			 WHERE metric_name = 'heart_rate_variability'
			   AND quality = 'ok'
			   AND date >= $1
			   AND date <  $2
			   AND (SUBSTRING(date, 12, 2) >= '23' OR SUBSTRING(date, 12, 2) < '09')`, fromStr, untilStr
	case ChannelResp:
		return `
			SELECT qty, date
			  FROM metric_points
			 WHERE metric_name = 'respiratory_rate'
			   AND quality = 'ok'
			   AND date >= $1
			   AND date <  $2`, fromStr, untilStr
	case ChannelTemp:
		return `
			SELECT qty, date
			  FROM metric_points
			 WHERE metric_name = 'wrist_temperature'
			   AND quality = 'ok'
			   AND date >= $1
			   AND date <  $2`, fromStr, untilStr
	default:
		return "", "", ""
	}
}

// parseBaselineSampleTS handles the three timestamp formats this
// codebase stores:
//
//   - "YYYY-MM-DD HH:MM:SS ±TZ" (metric_points.date)
//   - "YYYY-MM-DD HH:00"        (hourly_metrics.hour — no seconds, no TZ)
//   - "YYYY-MM-DD"              (daily_scores.date — date-only)
//
// Returns the zero Time on parse failure — callers treat it as "no
// timestamp known" and skip the staleness check.
func parseBaselineSampleTS(s string, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05 -0700",
		"2006-01-02 15:04",
		"2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t
		}
	}
	return time.Time{}
}
