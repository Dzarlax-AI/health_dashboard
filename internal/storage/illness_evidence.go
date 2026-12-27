package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// BuildIllnessEvidenceInput constructs the date-aligned evidence object for
// the evaluated local date. Storage reads the raw facts (baselines, daily
// values, loads, flags); every threshold, z-score, estimator choice and
// day count is computed by the dbt macros illness_*_v1. A failed evaluation
// is an error, never a partial input.
func (s *DB) BuildIllnessEvidenceInput(date string, checkin *health.SubjectiveCheckinSummary) (health.IllnessEvidenceInput, error) {
	ctx, cancel := longCtx()
	defer cancel()
	return s.buildIllnessEvidenceInput(ctx, date, checkin, nil)
}

// BuildIllnessEvidenceInputContext is the caller-bounded form: the load
// recomputation honours ctx cancellation, which is then the returned error.
func (s *DB) BuildIllnessEvidenceInputContext(ctx context.Context, date string, checkin *health.SubjectiveCheckinSummary) (health.IllnessEvidenceInput, error) {
	return s.buildIllnessEvidenceInput(ctx, date, checkin, nil)
}

// illnessNightSeriesLookbackDays: the baseline of D-2 reads the nights D-31..D-9 and the night macro
// looks 3 days further back (NightSeriesContext), so one range from D-34 serves D, D-1 and D-2.
const illnessNightSeriesLookbackDays = 2 + 32

// illnessNightMethod is the method of the pulse and HRV evidence: the night value against the
// median/MAD of the same-cohort nights D-29..D-7. A reason (no_observation, cohort_warming,
// low_coverage) follows it when the channel is absent.
const illnessNightMethod = "night_median_mad"

// illnessNightMinCoverage is the lowest hour coverage of a provisional night that may feed the pulse
// channel (S4-8): a short partial night biases the median upward.
const illnessNightMinCoverage = 2.0 / 3.0

// illnessObjectiveLookbackDays is the evaluated day plus the days before it
// that feed the objective persistence pattern.
const illnessObjectiveLookbackDays = 3

// illnessSleepNight is a published sleep night that owns the evaluated day's
// sleep channel: its total (nil: the night has no total) and the dated prior
// nights the sleep z-score is measured against.
type illnessSleepNight struct {
	Total    *float64
	Baseline sleepBaseline
}

// illnessSleepMethodSuffix marks the published-night estimator in the signal method.
const illnessSleepMethodSuffix = "local_shadow_sleep"

// row is the sleep input row of illness_channels_v1 for date: the daily
// mean/SD estimator over the supplied nights, dated so freshness is enforced.
func (n *illnessSleepNight) row(date string) illnessChannelRow {
	suffix := illnessSleepMethodSuffix
	return illnessChannelRow{
		Day: date, Key: "sleep", Metric: "sleep_total", Unit: "hr",
		DailyPresent: true, DailyValue: n.Total, DailySource: "daily_scores",
		DailyVals: n.Baseline.Values, DailyDates: n.Baseline.Dates, DailySuffix: &suffix,
	}
}

func (s *DB) buildIllnessEvidenceInput(ctx context.Context, date string, checkin *health.SubjectiveCheckinSummary, sleep *illnessSleepNight) (health.IllnessEvidenceInput, error) {
	return s.buildIllnessPair(ctx, date, checkin, sleep, nil)
}

func (s *DB) buildIllnessPair(ctx context.Context, date string, checkin *health.SubjectiveCheckinSummary, sleep *illnessSleepNight, joint *health.IllnessSignalsDoc) (health.IllnessEvidenceInput, error) {
	// Every step below reads through ctx and is skipped once ctx is done, so a
	// cancelled or expired caller is not held by locks or slow reads.
	loc := s.reportTZLocationContext(ctx)
	in := health.IllnessEvidenceInput{Date: date, SubjectiveCheckin: checkin}
	if err := ctx.Err(); err != nil {
		return in, err
	}
	// One night-series load per evaluation: today, D-1 and D-2 of the pulse and HRV channels, and each
	// date's baseline, are read from it (S4-1, S4-2). Dates before D-2-29 are outside every baseline.
	timings := StageTimingsFrom(ctx)
	end := timings.Track("illness_nights")
	nights, err := s.NightSeriesContext(ctx, subtractDays(date, illnessNightSeriesLookbackDays), date)
	end()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return in, ctxErr
		}
		return in, fmt.Errorf("illness night series: %w", err)
	}
	rows := s.illnessChannelRows(ctx, date, true, sleep == nil, loc, nights)
	if sleep != nil {
		rows = append(rows, sleep.row(date))
	}
	if err := ctx.Err(); err != nil {
		return in, err
	}
	// One load recomputation per date for the whole build: today's value
	// feeds both the evidence signal and the 4-day pattern.
	end = timings.Track("illness_load")
	loads := s.illnessLoadWindow(ctx, date, autonomicPatternWindowDays, loc)
	end()
	loadRows := s.illnessLoadRows(ctx, date, loads, autonomicPatternWindowDays)
	s.attachIllnessLoadHistory(ctx, date, loadRows)
	in.SpO2LowCluster = s.spO2ClusterEvidenceContext(ctx, date)
	if in.SpO2LowLevel, err = s.oxygenLowLevel(ctx, date); err != nil {
		return in, err
	}
	if err := ctx.Err(); err != nil {
		return in, err
	}
	flags := currentStressFlags(s.stressFlagsForDate(ctx, date))
	end = timings.Track("illness_prior_days")
	if err := ctx.Err(); err != nil {
		end()
		return in, err
	}
	for i := 1; i < illnessObjectiveLookbackDays; i++ {
		rows = append(rows, s.illnessChannelRows(ctx, subtractDays(date, i), false, false, loc, nights)...)
		if err := ctx.Err(); err != nil {
			end()
			return in, err
		}
	}
	end()
	out, err := s.evaluateIllnessEvidence(ctx, date, rows, loadRows, flags)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return in, ctxErr
		}
		return in, fmt.Errorf("illness evidence evaluation: %w", err)
	}
	in.RespiratoryRate, in.RHR, in.HRV = out.picked["resp"], out.picked["rhr"], out.picked["hrv"]
	in.WristTempDeviation, in.SpO2Average = out.picked["temp"], out.picked["spo2"]
	in.SleepDisruption = out.picked["sleep"]
	in.SustainedHRLoad = out.load
	in.StressFlags = out.flags
	in.ObjectivePatternDays = out.objectiveDays
	in.AutonomicPatternDays = out.autonomicDays
	if joint != nil {
		*joint = out.jointDoc(in)
	}
	return in, nil
}

// illnessChannelRow is one metric's raw estimator facts for one local day, the
// input row of illness_channels_v1.
type illnessChannelRow struct {
	Day          string    `json:"day"`
	Key          string    `json:"key"`
	Metric       string    `json:"metric"`
	Unit         string    `json:"unit"`
	ChPresent    bool      `json:"ch_present"`
	ChOK         bool      `json:"ch_ok"`
	ChState      string    `json:"ch_state"`
	ChAgeNs      int64     `json:"ch_age_ns"`
	ChMedian     float64   `json:"ch_median"`
	ChMADSD      float64   `json:"ch_mad_sd"`
	ChN          int       `json:"ch_n"`
	ChToday      float64   `json:"ch_today"`
	ChMethod     *string   `json:"ch_method"` // nil: personal_baseline_mad
	ChReason     *string   `json:"ch_reason"` // why an absent night channel is absent (cohort_warming: status warmup)
	ChZ          *float64  `json:"ch_z"`      // night z_today of the shared baseline; nil: (today - median) / mad
	ChNight      bool      `json:"ch_night"`  // the channel is the night series (ChZ, ChDates = baseline nights)
	ChVals       []float64 `json:"ch_vals"`   // date medians of the channel before the day (illness_channels_v2)
	ChDates      []string  `json:"ch_dates"`  // the date of each ChVals value, or the baseline nights of a night row
	DailyPresent bool      `json:"daily_present"`
	DailyValue   *float64  `json:"daily_value"`
	DailySource  string    `json:"daily_source"`
	DailyVals    []float64 `json:"daily_vals"`
	DailyDates   []string  `json:"daily_dates"`
	DailySuffix  *string   `json:"daily_suffix"`
}

// illnessChannelRows reads the raw channel and daily_scores facts of one day.
// Pulse (rhr) and HRV come from the shared night series, one estimator, today and
// D-1/D-2 alike; the evaluated day also carries, when the caller has no sleep
// evidence of its own, the sleep estimator.
func (s *DB) illnessChannelRows(ctx context.Context, date string, evaluated, withSleep bool, loc *time.Location, nights *NightSeries) []illnessChannelRow {
	var rows []illnessChannelRow
	add := func(r illnessChannelRow) {
		if ctx.Err() == nil {
			rows = append(rows, r)
		}
	}
	day := func() illnessDayChannels {
		suffix := func(v string) *string { return &v }
		resp := s.channelDateRow(ctx, date, ChannelResp, "resp", "respiratory_rate", "br/min", loc)
		s.addDailyRaw(ctx, &resp, date, "respiratory_rate", "resp_avg")
		resp.DailySuffix = suffix("resp_avg")
		spo2 := illnessChannelRow{Day: date, Key: "spo2", Metric: "blood_oxygen_saturation", Unit: "%"}
		s.addDailyRaw(ctx, &spo2, date, "blood_oxygen_saturation", "spo2_avg")
		return illnessDayChannels{resp: resp, temp: s.channelDateRow(ctx, date, ChannelTemp, "temp", "wrist_temperature", "degC", loc), spo2: spo2}
	}
	var ch illnessDayChannels
	// In a grid pass each date's rows are read once: D-1 and D-2 of one
	// evaluation are the evaluated day of earlier ones (stage 6d).
	if batch := gridBatchFor(ctx, s); batch != nil && ctx.Err() == nil {
		ch = batch.dayChannels(date, day)
	} else {
		ch = day()
	}
	add(ch.resp)
	add(nightChannelRow(nights, date, health.NightChannelHR, "rhr", "resting_heart_rate", "bpm"))
	add(nightChannelRow(nights, date, health.NightChannelHRV, "hrv", "heart_rate_variability", "ms"))
	add(ch.temp)
	add(ch.spo2)
	if evaluated && withSleep {
		sleep := illnessChannelRow{Day: date, Key: "sleep", Metric: "sleep_total", Unit: "hr"}
		if nights != nil && nightsCarrySleep(nights.nights) {
			addDeviceSleep(&sleep, nights, date)
		} else {
			s.addDailyRaw(ctx, &sleep, date, "sleep_total", "sleep_total")
		}
		add(sleep)
	}
	return rows
}

// nightChannelRow is the pulse or HRV input row of illness_channels_v1 for one wake date, from the
// night series: the observation against Baseline(date), z = (night - median) / MAD (ZToday("median_mad")).
// A date without a night, with a still-warming cohort baseline, or (pulse) with a provisional night under
// the coverage minimum has no usable channel; the reason is kept, the value is never 0 or a daily
// fallback (S4-6).
func nightChannelRow(nights *NightSeries, date, channel, key, metric, unit string) illnessChannelRow {
	method := illnessNightMethod
	row := illnessChannelRow{Day: date, Key: key, Metric: metric, Unit: unit, ChPresent: true, ChMethod: &method, ChNight: true}
	absent := func(reason string) illnessChannelRow {
		row.ChReason = &reason
		method := illnessNightMethod + ":" + reason
		row.ChMethod = &method
		return row
	}
	obs := nights.Observation(date, channel)
	if obs == nil {
		return absent(health.NightBaselineNoObservation)
	}
	if channel == health.NightChannelHR && nightHRTooShort(obs) {
		return absent("low_coverage")
	}
	bl := nights.Baseline(date, channel)
	row.ChN = bl.N
	z := bl.ZToday(health.NightEstimatorMedianMAD)
	if z == nil || !isFiniteFloat(obs.Value) || !isFiniteFloat(bl.Median) || !isFiniteFloat(bl.MAD) {
		row.ChN = 0
		if bl.Reason == health.NightBaselineCohortWarming {
			return absent(health.NightBaselineCohortWarming)
		}
		return absent(health.NightBaselineNoObservation)
	}
	// The z comes from the shared baseline (ZToday), whatever scale it works on (HRV is on ln, heart rate
	// linear); the displayed baseline is the cohort median in the unit of the value.
	level, dates, ok := nightCohortMedian(nights, date, channel, obs.Cohort())
	if !ok || !isFiniteFloat(*z) {
		return absent(health.NightBaselineNoObservation)
	}
	row.ChOK, row.ChState = true, "ready"
	row.ChMedian, row.ChMADSD, row.ChToday, row.ChZ = level, bl.MAD, obs.Value, z
	// The baseline nights feed the freshness rule of illness_channels_v2.
	row.ChDates = dates
	for _, d := range dates {
		row.ChVals = append(row.ChVals, nights.CohortObservation(d, obs).Value)
	}
	return row
}

// nightCohortMedian is the median, in the unit of the observations, of the channel's nights D-29..D-7 in
// the given cohort (the nights the baseline is built from), and their dates in ascending order.
func nightCohortMedian(nights *NightSeries, date, channel, cohort string) (float64, []string, bool) {
	var vals []float64
	var dates []string
	for d, row := range nights.nights {
		if d > subtractDays(date, 7) || d < subtractDays(date, 29) {
			continue
		}
		for _, o := range row.observations(d, channel) {
			if o.Cohort() == cohort && o.Value > 0 {
				vals = append(vals, o.Value)
				dates = append(dates, d)
				break
			}
		}
	}
	if len(vals) == 0 {
		return 0, nil, false
	}
	sort.Strings(dates)
	sort.Float64s(vals)
	n := len(vals)
	if n%2 == 1 {
		return vals[n/2], dates, true
	}
	return (vals[n/2-1] + vals[n/2]) / 2, dates, true
}

// nightHRTooShort reports a provisional pulse night whose hour coverage is under illnessNightMinCoverage:
// such a night may not drive an illness evidence or the rhr_shift flag (S4-8). A committed night passed
// the formula 5 minimum already.
func nightHRTooShort(o *NightObservation) bool {
	return o != nil && o.Provisional && o.Coverage < illnessNightMinCoverage
}

// illnessChannelWindowDays is the window of the date medians a channel baseline is built from.
const illnessChannelWindowDays = 30

// channelDateRow reads the channel facts of illness_channels_v2: today's median and the median of each
// local date of the 30 days before (positive, finite, quality ok points; one value per date). The macro
// builds the baseline over those dates. No reading today leaves ChOK false; the dates still say whether the
// channel is warming up.
func (s *DB) channelDateRow(ctx context.Context, date string, channel BaselineChannel, key, metric, unit string, loc *time.Location) illnessChannelRow {
	row := illnessChannelRow{Day: date, Key: key, Metric: metric, Unit: unit, ChPresent: true}
	d, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return row
	}
	from, until := channelBaselineWindow(channel, d, illnessChannelWindowDays, loc)
	source, fromKey, untilKey := baselineSampleSource(channel, from, until, loc)
	if source == "" {
		return row
	}
	rows, err := s.pool.Query(ctx, `select substring(p.date, 1, 10), percentile_cont(0.5) within group (order by p.qty)::float8
		from (`+source+`) as p(qty, date)
		where p.qty > 0 and p.qty < 'Infinity'::float8
		group by 1 order by 1`, fromKey, untilKey)
	if err != nil {
		return row
	}
	samples, err := pgx.CollectRows(rows, pgx.RowToStructByPos[dailyBaselineRow])
	if err != nil {
		return row
	}
	for _, r := range samples {
		row.ChDates = append(row.ChDates, r.Date)
		row.ChVals = append(row.ChVals, r.Value)
	}
	today, todayOK, err := s.todayChannelMedianContext(ctx, date, channel, loc)
	if err != nil || !todayOK || !isFiniteFloat(today) || today <= 0 {
		return row
	}
	row.ChOK, row.ChToday = true, today
	return row
}

// addDailyRaw attaches the daily_scores estimator facts: today's value, its
// source and the 30 prior days of column values.
func (s *DB) addDailyRaw(ctx context.Context, row *illnessChannelRow, date, metric, column string) {
	row.DailyPresent = true
	value, source, ok := s.dailyMetricCurrentValue(ctx, date, metric, column)
	if !ok {
		return
	}
	row.DailyValue, row.DailySource = &value, source
	samples, err := readDailyCatalogRows(ctx, s, `
        SELECT substring(date::text,1,10), `+column+`::float8 FROM %s AS daily_scores
        WHERE date >= $1 AND date < $2 AND `+column+` IS NOT NULL`,
		pgx.RowToStructByPos[dailyBaselineRow], subtractDays(date, 30), date)
	if err != nil {
		return
	}
	for _, r := range samples {
		if !isFiniteFloat(r.Value) {
			continue
		}
		row.DailyDates = append(row.DailyDates, r.Date)
		row.DailyVals = append(row.DailyVals, r.Value)
	}
}

// addDeviceSleep is addDailyRaw for sleep read from the device nights: the night of
// date against the 30 nights before it of the same device.
func addDeviceSleep(row *illnessChannelRow, nights *NightSeries, date string) {
	row.DailyPresent = true
	anchor := nights.nights[date].channel(nightChannelSleep)
	if anchor == nil {
		return
	}
	value := anchor.Value
	row.DailyValue, row.DailySource = &value, "grid_device_nights"
	for i := 30; i >= 1; i-- {
		d := subtractDays(date, i)
		if c := nights.nights[d].ofCohort(nightChannelSleep, anchor); c != nil {
			row.DailyDates, row.DailyVals = append(row.DailyDates, d), append(row.DailyVals, c.Value)
		}
	}
}

// illnessLoadRow is one day's stored-load state plus the activity facts of
// illness_hr_load_v1.
type illnessLoadRow struct {
	Day       string   `json:"day"`
	LoadState string   `json:"load_state"`
	LoadValue float64  `json:"load_value"`
	Steps     *float64 `json:"steps"`
	StepsBase float64  `json:"steps_base"`
	Cal       *float64 `json:"cal"`
	CalBase   float64  `json:"cal_base"`
	// LoadHist is the measured load history of the illnessLoadHistoryDays dates before the row's own date
	// (attachIllnessLoadHistory): illness_hr_load_v2 derives the row's personal thresholds from it.
	LoadHist []float64 `json:"load_hist"`
}

func (s *DB) illnessLoadRows(ctx context.Context, date string, loads map[string]illnessLoad, days int) []illnessLoadRow {
	var rows []illnessLoadRow
	for i := 0; i < days; i++ {
		d := subtractDays(date, i)
		l, found := loads[d]
		if !found {
			continue
		}
		row := illnessLoadRow{Day: d, LoadState: l.state, LoadValue: l.value}
		// Only the evaluated day and strong load days can carry a prodrome.
		if l.state == "ok" && (i == 0 || l.value >= health.IllnessLoadStrong) {
			read := func() illnessDayActivity {
				var a illnessDayActivity
				if v, ok := s.dailyScoreValue(ctx, d, "steps"); ok {
					a.steps = &v
				}
				if v, ok := s.dailyScoreValue(ctx, d, "calories"); ok {
					a.cal = &v
				}
				a.stepsBase = s.illnessActivityBase(ctx, d, "steps")
				a.calBase = s.illnessActivityBase(ctx, d, "calories")
				return a
			}
			var a illnessDayActivity
			if batch := gridBatchFor(ctx, s); batch != nil && ctx.Err() == nil {
				a = batch.dayActivity(d, read)
			} else {
				a = read()
			}
			row.Steps, row.Cal, row.StepsBase, row.CalBase = a.steps, a.cal, a.stepsBase, a.calBase
		}
		rows = append(rows, row)
	}
	return rows
}

// illnessActivityBase is the 28-day activity mean before day over finite positive values only: a stored
// NaN or Infinity is a gap, not a value that poisons the whole base. Since illness_hr_load_v2 a day is
// 'normal' only when both steps and calories have a valid base, so a single bad row must not turn every
// later day 'unknown'. 0 when there is no valid value (the macro reads that as no comparison).
// chronicAvgContext is left unchanged: it feeds the versioned Energy Bank ACWR.
func (s *DB) illnessActivityBase(ctx context.Context, day, col string) float64 {
	if col != "steps" && col != "calories" {
		return 0
	}
	var v *float64
	err := s.pool.QueryRow(ctx, `SELECT AVG(`+col+`) FROM daily_scores
		WHERE SUBSTRING(date, 1, 10) >= $1 AND SUBSTRING(date, 1, 10) <= $2
		  AND `+col+` > 0 AND `+col+` < 'Infinity'`,
		subtractDays(day, 28), subtractDays(day, 1)).Scan(&v)
	if err != nil || v == nil || !isFiniteFloat(*v) {
		return 0
	}
	return *v
}

// jointDoc supplies decision inputs without changing the original measurements.
func (o illnessEvidenceResult) jointDoc(in health.IllnessEvidenceInput) health.IllnessSignalsDoc {
	doc := in.SignalsDoc()
	doc.ObjectiveDays = o.jointDays
	if doc.RHR != nil && doc.RHR.Status == "ok" {
		doc.RHR.ZScore = o.jointHR
	}
	if doc.HRV != nil && doc.HRV.Status == "ok" {
		doc.HRV.ZScore = o.jointHRV
	}
	return doc
}

type illnessEvidenceResult struct {
	jointDays         int
	jointHR, jointHRV *float64
	picked            map[string]*health.MetricEvidenceInput
	load              *health.MetricEvidenceInput
	flags             []string
	objectiveDays     int
	autonomicDays     int
}

// illnessChannelColumns is the jsonb_to_recordset column list of illnessChannelRow.
const illnessChannelColumns = `day text, key text, metric text, unit text,
	ch_present bool, ch_ok bool, ch_state text, ch_age_ns bigint, ch_median float8, ch_mad_sd float8, ch_n int, ch_today float8, ch_method text, ch_reason text, ch_z float8,
	ch_night bool, ch_vals float8[], ch_dates text[],
	daily_present bool, daily_value float8, daily_source text, daily_vals float8[], daily_dates text[], daily_suffix text`

var illnessEvidenceSQL = `with raw as (
	select * from jsonb_to_recordset($1::jsonb) as r(` + illnessChannelColumns + `)
), channels as (` + "\n" + dbtmetrics.IllnessChannelsV2SQL("raw") + `
), pattern as (` + "\n" + dbtmetrics.IllnessPatternDaysSQL("channels") + `
), support as (` + dbtmetrics.IllnessJointSevenSQL("raw") + `
), confirmed as (
    select c.day,c.key,c.estimator,c.value,c.baseline,c.status,
           case when c.key='rhr' then s.joint when c.key='hrv' then -s.joint else c.z_score end as z_score
    from channels c left join support s using(day)
), confirmed_pattern as (` + dbtmetrics.IllnessPatternDaysSQL("confirmed") + `
), load_raw as (
	select * from jsonb_to_recordset($2::jsonb) as r(day text, load_state text, load_value float8,
		steps float8, steps_base float8, cal float8, cal_base float8, load_hist float8[])
), loads as (` + "\n" + dbtmetrics.IllnessHRLoadV2SQL("load_raw") + `
), flag_in as (
	select $3::text as day, $4::text[] as flags,
		(select status from channels where day = $3 and key = 'temp' and estimator = 'channel') as temp_status,
		(select status from channels where day = $3 and key = 'resp' and estimator = 'channel') as resp_status,
		(select status from channels where day = $3 and key = 'hrv' and estimator = 'channel') as hrv_status
), fresh_flags as (` + "\n" + dbtmetrics.IllnessStressFlagsSQL("flag_in") + `
)
select coalesce((select jsonb_agg(to_jsonb(c)) from channels c where c.day = $3 and c.estimator = 'picked'), '[]'::jsonb),
       coalesce((select pattern_days from pattern), 0),
       (select to_jsonb(l) from loads l where l.day = $3),
       coalesce((select autonomic_days from loads limit 1), 0),
       (select flags from fresh_flags), (select pattern_days from confirmed_pattern),
       (select z_score from confirmed where day=$3 and key='rhr' and estimator='picked'),
       (select z_score from confirmed where day=$3 and key='hrv' and estimator='picked')`

type illnessEvidenceRow struct {
	Key      string  `json:"key"`
	Metric   string  `json:"metric"`
	Unit     string  `json:"unit"`
	Value    float64 `json:"value"`
	Baseline float64 `json:"baseline"`
	ZScore   float64 `json:"z_score"`
	Status   string  `json:"status"`
	Method   string  `json:"method"`
}

type illnessEvidenceRaw struct {
	evidence, load []byte
	out            illnessEvidenceResult // the scanned columns only
}

// illnessEvidenceMemoKey is the input with every day written as its distance
// from date, or "" when a channel carries dated samples: without them the days
// of the rows are the only dates of the input and the result depends on their
// distance alone.
func illnessEvidenceMemoKey(date string, channels []illnessChannelRow, channelJSON, loadJSON []byte, flags []string) string {
	for _, c := range channels {
		if len(c.ChDates) > 0 || len(c.DailyDates) > 0 {
			return ""
		}
	}
	doc := string(channelJSON) + string(loadJSON)
	for i := 0; i < max(illnessObjectiveLookbackDays, autonomicPatternWindowDays); i++ {
		doc = strings.ReplaceAll(doc, `"`+subtractDays(date, i)+`"`, fmt.Sprintf(`"D-%d"`, i))
	}
	return evalMemoKey("illness-evidence", doc, flags)
}

func (s *DB) evaluateIllnessEvidence(ctx context.Context, date string, channels []illnessChannelRow, loads []illnessLoadRow, flags []string) (illnessEvidenceResult, error) {
	if channels == nil {
		channels = []illnessChannelRow{}
	}
	if loads == nil {
		loads = []illnessLoadRow{}
	}
	channelJSON, err := json.Marshal(channels)
	if err != nil {
		return illnessEvidenceResult{}, err
	}
	loadJSON, err := json.Marshal(loads)
	if err != nil {
		return illnessEvidenceResult{}, err
	}
	var evidenceJSON, loadEvidenceJSON []byte
	var out illnessEvidenceResult
	key := illnessEvidenceMemoKey(date, channels, channelJSON, loadJSON, flags)
	if m, ok := gridEvalMemoGet[illnessEvidenceRaw](ctx, s, key); ok {
		evidenceJSON, loadEvidenceJSON, out = m.evidence, m.load, m.out
		out.flags = slices.Clone(m.out.flags)
	} else {
		if err := s.pool.QueryRow(ctx, illnessEvidenceSQL, json.RawMessage(channelJSON), json.RawMessage(loadJSON), date, flags).
			Scan(&evidenceJSON, &out.objectiveDays, &loadEvidenceJSON, &out.autonomicDays, &out.flags, &out.jointDays, &out.jointHR, &out.jointHRV); err != nil {
			return illnessEvidenceResult{}, err
		}
		kept := out
		kept.flags = slices.Clone(out.flags)
		gridEvalMemoPut(ctx, s, key, illnessEvidenceRaw{evidenceJSON, loadEvidenceJSON, kept})
	}
	var evidence []illnessEvidenceRow
	if err := json.Unmarshal(evidenceJSON, &evidence); err != nil {
		return illnessEvidenceResult{}, err
	}
	out.picked = make(map[string]*health.MetricEvidenceInput, len(evidence))
	for _, e := range evidence {
		out.picked[e.Key] = &health.MetricEvidenceInput{Metric: e.Metric, Value: e.Value, Baseline: e.Baseline,
			ZScore: e.ZScore, Unit: e.Unit, Method: e.Method, Status: e.Status}
	}
	if loadEvidenceJSON != nil {
		var l struct {
			Status          string   `json:"status"`
			Value           float64  `json:"value"`
			ActivityContext string   `json:"activity_context"`
			Mild            *float64 `json:"mild_threshold"`
			Strong          *float64 `json:"strong_threshold"`
		}
		if err := json.Unmarshal(loadEvidenceJSON, &l); err != nil {
			return illnessEvidenceResult{}, err
		}
		out.load = illnessLoadEvidence(l.Status, l.Value, l.ActivityContext)
		out.load.LoadMildThreshold, out.load.LoadStrongThreshold = l.Mild, l.Strong
	}
	return out, nil
}

// illnessLoadEvidence presents the macro's load row; stale and missing loads
// carry no value.
func illnessLoadEvidence(status string, value float64, activityContext string) *health.MetricEvidenceInput {
	switch status {
	case "warmup":
		// Too few measured days for a personal threshold (illness_hr_load_v2): no signal, no value.
		return &health.MetricEvidenceInput{Metric: "sustained_hr_load", Method: "sustained_hr_load_z", Status: "warmup", ActivityContext: "unknown"}
	case "stale":
		return &health.MetricEvidenceInput{Metric: "sustained_hr_load", Method: "sustained_hr_load_z", Status: "stale", ActivityContext: "unknown"}
	case "ok":
		return &health.MetricEvidenceInput{Metric: "sustained_hr_load", Value: value, Unit: "z-hours",
			Method: "sustained_hr_load_z", Status: "ok", ActivityContext: activityContext}
	}
	return &health.MetricEvidenceInput{Metric: "sustained_hr_load", Method: "sustained_hr_load_z", Status: "missing", ActivityContext: "unknown"}
}

const (
	// baselineStaleAge is the §4.1 staleness bound (14 days) shared with the
	// personal-baseline state machine. The macros hold their own copy.
	baselineStaleAge = 14 * 24 * time.Hour
)

// dailyScoreMetricEvidenceDetached evaluates one daily_scores estimator through
// the macro; it is the read used by the sleep-disruption provenance test.
func (s *DB) dailyScoreMetricEvidenceDetached(date, metric, column, unit string) *health.MetricEvidenceInput {
	ctx, cancel := queryCtx()
	defer cancel()
	row := illnessChannelRow{Day: date, Key: "daily", Metric: metric, Unit: unit}
	s.addDailyRaw(ctx, &row, date, metric, column)
	out, err := s.evaluateIllnessEvidenceKey(ctx, date, row)
	if err != nil {
		return &health.MetricEvidenceInput{Metric: metric, Unit: unit, Method: "daily_median_mad", Status: "missing"}
	}
	return out
}

func (s *DB) evaluateIllnessEvidenceKey(ctx context.Context, date string, row illnessChannelRow) (*health.MetricEvidenceInput, error) {
	out, err := s.evaluateIllnessEvidence(ctx, date, []illnessChannelRow{row}, nil, nil)
	if err != nil {
		return nil, err
	}
	return out.picked[row.Key], nil
}

func (s *DB) sustainedHRLoadEvidence(date string) *health.MetricEvidenceInput {
	ctx, cancel := queryCtx()
	defer cancel()
	loads := map[string]illnessLoad{date: s.illnessLoadForDate(ctx, date, s.reportTZLocationContext(ctx))}
	rows := s.illnessLoadRows(ctx, date, loads, 1)
	s.attachIllnessLoadHistory(ctx, date, rows)
	out, err := s.evaluateIllnessEvidence(ctx, date, nil, rows, nil)
	if err != nil || out.load == nil {
		return illnessLoadEvidence("missing", 0, "")
	}
	return out.load
}

// illnessLoadForDate returns the sustained HR load on the scale the illness
// thresholds (health.IllnessLoadMild/Strong) were validated on, plus a state:
// ok | stale | missing.
//
// The persisted daily_scores.sustained_hr_load was built at whatever
// energy.z_threshold was live when the day was written, and that provenance is
// not stored, so the stored number is never compared against illness
// thresholds. It only tells us whether the writer measured the day (non-NULL,
// no gate flag); the value itself is rebuilt at the reference threshold.
// Row, load and flags are read in one statement so they cannot disagree, and
// any read error is "missing", never "ok".
func (s *DB) illnessLoadForDate(ctx context.Context, date string, loc *time.Location) illnessLoad {
	v, st := s.illnessLoadValue(ctx, date, loc)
	return illnessLoad{value: v, state: st}
}

// illnessLoad is one date's reference-scale load and its state
// (ok | stale | missing).
type illnessLoad struct {
	value float64
	state string
}

const autonomicPatternWindowDays = 4

// illnessLoadHistoryDays is the window of the personal load thresholds (illness_hr_load_v2).
const illnessLoadHistoryDays = 60

// attachIllnessLoadHistory sets on each load row the measured sustained_hr_load of the
// illnessLoadHistoryDays dates before that row's date: stored loads that are not NULL (a gated day stores
// NULL since cache v2) and not flagged stale or accruing, read once for the whole window. They are on the
// reference scale only when energy.z_threshold is the reference threshold; otherwise every history is
// empty and the load channel is warming (no personal threshold, no signal). Residual risk: a day stored
// before a threshold change or before the formula 4 recompute keeps its old scale until it is rewritten.
func (s *DB) attachIllnessLoadHistory(ctx context.Context, date string, rows []illnessLoadRow) {
	for i := range rows {
		rows[i].LoadHist = []float64{}
	}
	threshold, err := s.energyZThresholdContext(ctx)
	if err != nil || threshold != health.IllnessLoadReferenceZThreshold || len(rows) == 0 {
		return
	}
	earliest := date
	for _, r := range rows {
		if r.Day < earliest {
			earliest = r.Day
		}
	}
	type dated struct {
		Date  string
		Value float64
	}
	q, err := s.pool.Query(ctx, `select date::text, sustained_hr_load::float8
		from daily_scores
		where date >= $1 and date < $2 and sustained_hr_load is not null
		  and sustained_hr_load >= 0 and sustained_hr_load < 'Infinity'::real
		  and not (coalesce(stress_flags, '{}') && array['stale_stress','data_accruing']::text[])
		order by date`, subtractDays(earliest, illnessLoadHistoryDays), date)
	if err != nil {
		return
	}
	hist, err := pgx.CollectRows(q, pgx.RowToStructByPos[dated])
	if err != nil {
		return
	}
	for i := range rows {
		from := subtractDays(rows[i].Day, illnessLoadHistoryDays)
		for _, h := range hist {
			if h.Date >= from && h.Date < rows[i].Day {
				rows[i].LoadHist = append(rows[i].LoadHist, h.Value)
			}
		}
	}
}

// illnessLoadWindow resolves the loads for date and the days before it once.
func (s *DB) illnessLoadWindow(ctx context.Context, date string, days int, loc *time.Location) map[string]illnessLoad {
	// Each date's load is an independent read: on a pool the dates are read
	// side by side, inside a transaction one after another (readLane).
	// In a grid pass neighbouring dates share their load days: each date's load
	// is read once per pass (it depends on that date's data only).
	batch, _ := ctx.Value(gridNightBatchKey{}).(*gridNightBatch)
	if batch != nil && batch.db != s {
		batch = nil
	}
	lanes := make([]*readLane[illnessLoad], days)
	for i := range lanes {
		d := subtractDays(date, i)
		lanes[i] = startReadLane(s, func() (illnessLoad, error) {
			if batch != nil {
				return batch.load(d, func() illnessLoad { return s.illnessLoadForDate(ctx, d, loc) }), nil
			}
			return s.illnessLoadForDate(ctx, d, loc), nil
		})
	}
	for _, lane := range lanes {
		defer lane.wait()
	}
	out := make(map[string]illnessLoad, days)
	for i, lane := range lanes {
		out[subtractDays(date, i)], _ = lane.result()
	}
	return out
}

func (s *DB) illnessLoadValue(ctx context.Context, date string, loc *time.Location) (float64, string) {
	var stored *float64
	var flags []string
	err := s.pool.QueryRow(ctx, `SELECT sustained_hr_load, COALESCE(stress_flags, ARRAY[]::text[])
		FROM daily_scores WHERE date = $1`, date).Scan(&stored, &flags)
	if err != nil {
		return 0, "missing"
	}
	// Legacy rows hold (0, stale_stress): the flag alone makes them stale.
	for _, f := range flags {
		if f == "stale_stress" || f == "data_accruing" {
			return 0, "stale"
		}
	}
	if stored == nil || !isFiniteFloat(*stored) {
		return 0, "missing"
	}
	return s.referenceHRLoadContext(ctx, date, loc)
}

// referenceHRLoadContext recomputes the day's load at the reference z
// threshold through the writer's own prerequisite read (coverage gate,
// baseline, series), so a day is measurable here exactly when the writer
// could measure it. A baseline older than 14 days is stale, not ok.
func (s *DB) referenceHRLoadContext(ctx context.Context, date string, loc *time.Location) (float64, string) {
	in, err := s.stressLoadInputsContext(ctx, date, loc)
	if err != nil {
		return 0, "missing"
	}
	if in.gated != "" || in.baselineStale {
		return 0, "stale"
	}
	heartRates := make([]float64, len(in.series))
	covered := make([]bool, len(in.series))
	for i, h := range in.series {
		heartRates[i], covered[i] = h.Median5minMinHR, h.CoverageOK
	}
	var hourZ []float64
	var overshoot float64
	if err := s.pool.QueryRow(ctx, hourlyStressSeriesSQL, heartRates, covered, in.bl.Median, in.bl.MADSD).Scan(&hourZ, &overshoot); err != nil {
		return 0, "missing"
	}
	var load *float64
	var flags []string
	if err := s.pool.QueryRow(ctx, dbtmetrics.BriefingStressSignalsSQL(), hourZ, health.IllnessLoadReferenceZThreshold,
		nil, nil, nil, nil, nil).Scan(&load, &flags); err != nil {
		return 0, "missing"
	}
	if load == nil {
		// No usable hourly z-value: unmeasured, same as the writer's gate.
		return 0, "stale"
	}
	if !isFiniteFloat(*load) {
		return 0, "missing"
	}
	return *load, "ok"
}

func (s *DB) dailyScoreValue(ctx context.Context, date, column string) (float64, bool) {

	var v *float64
	err := s.pool.QueryRow(ctx, `SELECT `+column+` FROM daily_scores WHERE date = $1`, date).Scan(&v)
	if err != nil || v == nil || !isFiniteFloat(*v) {
		return 0, false
	}
	return *v, true
}

func (s *DB) dailyMetricCurrentValue(ctx context.Context, date, metric, column string) (float64, string, bool) {
	if value, ok := s.dailyScoreValue(ctx, date, column); ok {
		return value, "daily_scores", true
	}
	if value, ok := s.metricPointsDailyValue(ctx, date, metric); ok {
		return value, "metric_points", true
	}
	return 0, "", false
}

// metricPointsDailyValue is the day value of one device over the raw points, for a day the
// cache has not caught up with. Sleep has its own table and no such fallback.
func (s *DB) metricPointsDailyValue(ctx context.Context, date, metric string) (float64, bool) {
	if metric == "sleep_total" {
		return 0, false
	}
	var v float64
	err := s.pool.QueryRow(ctx, `SELECT value FROM (`+rawDayValuesSQL(rawDayPoints("substring(date,1,10) = $2"))+`) v`, metric, date).Scan(&v)
	if err != nil || !isFiniteFloat(v) {
		return 0, false
	}
	return v, true
}

type dailyBaselineRow struct {
	Date  string
	Value float64
}

func (s *DB) spO2ClusterEvidence(date string) *health.SpO2ClusterEvidence {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.spO2ClusterEvidenceContext(ctx, date)
}

func (s *DB) spO2ClusterEvidenceContext(ctx context.Context, date string) *health.SpO2ClusterEvidence {
	rows, err := s.pool.Query(ctx, `with oxygen_samples as (
        select source, qty, quality from metric_points
        where metric_name='blood_oxygen_saturation' and substring(date,1,10)=$1
    ) select * from (`+dbtmetrics.OxygenClusterRowsSQL+`) rows order by source`, date)
	out := &health.SpO2ClusterEvidence{Status: "missing"}
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var device health.SpO2SourceEvidence
		if err := rows.Scan(&device.Source, &device.Count, &device.Min, &device.Avg,
			&device.Below94Count, &device.Below92Count, &device.Window,
			&out.ValidReadings, &out.Min, &out.Avg, &out.Below94Count, &out.Below92Count); err != nil {
			return &health.SpO2ClusterEvidence{Status: "missing"}
		}
		out.Sources = append(out.Sources, device)
	}
	if rows.Err() != nil {
		return &health.SpO2ClusterEvidence{Status: "missing"}
	}
	if out.ValidReadings > 0 {
		out.Status = "ok"
	}
	return out
}

func (s *DB) stressFlagsForDate(ctx context.Context, date string) []string {

	var flags []string
	_ = s.pool.QueryRow(ctx, `SELECT COALESCE(stress_flags, ARRAY[]::text[]) FROM daily_scores WHERE date = $1`, date).Scan(&flags)
	return flags
}

func avgFloat(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals))
}

func stddevFloat(vals []float64) float64 {
	if len(vals) < 2 {
		return 0
	}
	mean := avgFloat(vals)
	var sum float64
	for _, v := range vals {
		d := v - mean
		sum += float64(d * d) // no fused multiply-add: same result on every platform
	}
	return math.Sqrt(sum / float64(len(vals)))
}
