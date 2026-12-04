package storage

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// BuildIllnessEvidenceInput constructs the date-aligned evidence object for
// the evaluated local date. The health package scores this object; storage
// owns the date alignment and aggregate source summaries.
func (s *DB) BuildIllnessEvidenceInput(date string, checkin *health.SubjectiveCheckinSummary) health.IllnessEvidenceInput {
	ctx, cancel := longCtx()
	defer cancel()
	return s.buildIllnessEvidenceInput(ctx, date, checkin, nil)
}

// BuildIllnessEvidenceInputContext is the caller-bounded form: the load
// recomputation honours ctx cancellation.
func (s *DB) BuildIllnessEvidenceInputContext(ctx context.Context, date string, checkin *health.SubjectiveCheckinSummary) health.IllnessEvidenceInput {
	return s.buildIllnessEvidenceInput(ctx, date, checkin, nil)
}

func (s *DB) buildIllnessEvidenceInput(ctx context.Context, date string, checkin *health.SubjectiveCheckinSummary, sleep *health.MetricEvidenceInput) health.IllnessEvidenceInput {
	// Every step below reads through ctx and is skipped once ctx is done, so a
	// cancelled or expired caller is not held by locks or slow reads.
	loc := s.reportTZLocationContext(ctx)
	if ctx.Err() != nil {
		return health.IllnessEvidenceInput{Date: date, SubjectiveCheckin: checkin}
	}
	resp := s.respiratoryEvidence(ctx, date, loc)
	personalRHRCandidate := s.channelMetricEvidenceN(ctx, date, ChannelHROvernight, "resting_heart_rate", "bpm", loc)
	personalRHR := personalRHRCandidate.in
	in := health.IllnessEvidenceInput{
		Date:               date,
		RespiratoryRate:    resp,
		RHR:                s.rhrEvidence(ctx, date, personalRHRCandidate),
		HRV:                s.channelMetricEvidence(ctx, date, ChannelHRV, "heart_rate_variability", "ms", loc),
		WristTempDeviation: s.channelMetricEvidence(ctx, date, ChannelTemp, "wrist_temperature", "degC", loc),
		SubjectiveCheckin:  checkin,
	}
	if ctx.Err() != nil {
		return in
	}
	in.SpO2Average = s.dailyScoreMetricEvidence(ctx, date, "blood_oxygen_saturation", "spo2_avg", "%")
	if sleep == nil {
		sleep = s.dailyScoreMetricEvidence(ctx, date, "sleep_total", "sleep_total", "hr")
	}
	in.SleepDisruption = sleep
	if ctx.Err() != nil {
		return in
	}
	// One load recomputation per date for the whole build: today's value
	// feeds both the evidence signal and the 4-day pattern.
	loads := s.illnessLoadWindow(ctx, date, autonomicPatternWindowDays, loc)
	in.SustainedHRLoad = s.sustainedHRLoadEvidenceFrom(ctx, date, loads[date])
	in.SpO2LowCluster = s.spO2ClusterEvidenceContext(ctx, date)
	if ctx.Err() != nil {
		return in
	}
	in.StressFlags = s.freshStressFlags(ctx, date, in.HRV, in.WristTempDeviation, loc)
	if ctx.Err() != nil {
		return in
	}
	in.ObjectivePatternDays = s.objectiveIllnessPatternDays(ctx, in, personalRHR, loc)
	in.AutonomicPatternDays = s.autonomicLoadPatternDays(ctx, date, loads)
	return in
}

func (s *DB) respiratoryEvidence(ctx context.Context, date string, loc *time.Location) *health.MetricEvidenceInput {
	channel := s.channelMetricEvidenceN(ctx, date, ChannelResp, "respiratory_rate", "br/min", loc)
	daily := s.dailyScoreMetricEvidenceN(ctx, date, "respiratory_rate", "resp_avg", "br/min")
	picked := selectEvidenceByQuality(daily, channel)
	if picked.source == evidenceSourceDaily {
		picked.in.Method = "daily_scores_mean_std:resp_avg"
	}
	return picked.in
}

func (s *DB) rhrEvidence(ctx context.Context, date string, channel evidenceCandidate) *health.MetricEvidenceInput {
	daily := s.dailyScoreMetricEvidenceN(ctx, date, "resting_heart_rate", "rhr_avg", "bpm")
	picked := selectEvidenceByQuality(daily, channel)
	if picked.source == evidenceSourceDaily {
		if strings.Contains(picked.in.Method, "metric_points") {
			picked.in.Method += ":rhr_avg"
		} else {
			picked.in.Method = "daily_scores_mean_std:rhr_avg"
		}
	}
	return picked.in
}

const (
	evidenceSourceChannel = "channel"
	evidenceSourceDaily   = "daily"
)

// evidenceCandidate is one estimator's reading plus the quality inputs used
// to choose between estimators: how many baseline samples back it.
type evidenceCandidate struct {
	in     *health.MetricEvidenceInput
	n      int
	source string
}

func evidenceStatusRank(in *health.MetricEvidenceInput) int {
	if in == nil {
		return 0
	}
	switch in.Status {
	case "ok":
		return 4
	case "warmup":
		return 3
	case "stale":
		return 2
	case "missing":
		return 1
	}
	return 0
}

// selectEvidenceByQuality chooses ONE estimator by data quality: a usable
// (ok) reading beats a warmup/stale/missing one; between two ok readings the
// one backed by more baseline samples wins; ties go to the robust
// median/MAD channel estimator. It never picks by comparing z-scores: taking
// the larger of two z-scores of the same quantity is an upward-biased
// estimator that manufactures illness signal from estimator noise.
func selectEvidenceByQuality(daily, channel evidenceCandidate) evidenceCandidate {
	dr, cr := evidenceStatusRank(daily.in), evidenceStatusRank(channel.in)
	switch {
	case dr > cr:
		return daily
	case cr > dr:
		return channel
	case dr == 4 && daily.n > channel.n:
		return daily
	}
	return channel
}

func (s *DB) channelMetricEvidence(ctx context.Context, date string, channel BaselineChannel, metric, unit string, loc *time.Location) *health.MetricEvidenceInput {
	return s.channelMetricEvidenceN(ctx, date, channel, metric, unit, loc).in
}

func (s *DB) channelMetricEvidenceN(ctx context.Context, date string, channel BaselineChannel, metric, unit string, loc *time.Location) evidenceCandidate {
	missing := evidenceCandidate{in: &health.MetricEvidenceInput{Metric: metric, Unit: unit, Method: "personal_baseline_mad", Status: "missing"}, source: evidenceSourceChannel}
	bl, ok, err := s.PersonalBaselineContext(ctx, date, channel, 30, loc)
	if err != nil || !ok {
		return missing
	}
	today, todayOK, err := s.todayChannelMedianContext(ctx, date, channel, loc)
	if err != nil || !todayOK {
		return missing
	}
	return evidenceCandidate{in: channelEvidenceFromBaseline(bl, today, metric, unit), n: bl.SampleCount, source: evidenceSourceChannel}
}

// channelEvidenceFromBaseline classifies a channel reading against its
// baseline. A baseline whose newest sample is older than the staleness bound
// is "stale", never "ok"; a short baseline is "warmup".
func channelEvidenceFromBaseline(bl PersonalBaselineResult, today float64, metric, unit string) *health.MetricEvidenceInput {
	status := "ok"
	if bl.State == CalibrationWarmup {
		status = "warmup"
		if bl.NewestAge > baselineStaleAge {
			status = "stale"
		}
	}
	if bl.MADSD <= 0 || !isFiniteFloat(bl.MADSD) {
		return &health.MetricEvidenceInput{
			Metric: metric, Value: today, Baseline: bl.Median,
			Unit: unit, Method: "personal_baseline_mad", Status: "missing",
		}
	}
	return &health.MetricEvidenceInput{
		Metric: metric, Value: today, Baseline: bl.Median,
		ZScore: (today - bl.Median) / bl.MADSD,
		Unit:   unit, Method: "personal_baseline_mad", Status: status,
	}
}

// baselineStaleAge is the §4.1 staleness bound (14 days) shared with the
// personal-baseline state machine.
const baselineStaleAge = 14 * 24 * time.Hour

func (s *DB) dailyScoreMetricEvidenceDetached(date, column, metric, unit string) *health.MetricEvidenceInput {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.dailyScoreMetricEvidence(ctx, date, column, metric, unit)
}

func (s *DB) dailyScoreMetricEvidence(ctx context.Context, date, metric, column, unit string) *health.MetricEvidenceInput {
	return s.dailyScoreMetricEvidenceN(ctx, date, metric, column, unit).in
}

func (s *DB) dailyScoreMetricEvidenceN(ctx context.Context, date, metric, column, unit string) evidenceCandidate {
	value, valueSource, ok := s.dailyMetricCurrentValue(ctx, date, metric, column)
	if !ok {
		return evidenceCandidate{in: &health.MetricEvidenceInput{Metric: metric, Unit: unit, Method: "daily_scores_mean_std", Status: "missing"}, source: evidenceSourceDaily}
	}
	avg, sd, n, newest, ok := s.dailyScoreBaselineAged(ctx, date, column, 30)
	return evidenceCandidate{in: dailyEvidenceFromBaseline(date, metric, unit, valueSource, value, avg, sd, n, newest, ok), n: n, source: evidenceSourceDaily}
}

func dailyEvidenceFromBaseline(date, metric, unit, valueSource string, value, avg, sd float64, n int, newest string, ok bool) *health.MetricEvidenceInput {
	if !ok {
		status := "missing"
		if n > 0 {
			status = "warmup"
		}
		return &health.MetricEvidenceInput{Metric: metric, Value: value, Unit: unit, Method: "daily_scores_mean_std", Status: status}
	}
	method := "daily_scores_mean_std"
	if valueSource == "metric_points" {
		method = "metric_points_current:daily_scores_mean_std"
	}
	// A baseline whose newest day is older than the §4.1 bound is stale: the
	// z-score would compare today against a distant past.
	status := "ok"
	if !dailyBaselineFresh(date, newest) {
		status = "stale"
	}
	return &health.MetricEvidenceInput{Metric: metric, Value: value, Baseline: avg, ZScore: (value - avg) / sd, Unit: unit, Method: method, Status: status}
}

func dailyBaselineFresh(date, newest string) bool {
	d, err1 := time.Parse(isoDate, date)
	nw, err2 := time.Parse(isoDate, newest)
	if err1 != nil || err2 != nil {
		return false
	}
	return d.Sub(nw) <= baselineStaleAge
}

func (s *DB) sustainedHRLoadEvidence(date string) *health.MetricEvidenceInput {
	ctx, cancel := queryCtx()
	defer cancel()

	return s.sustainedHRLoadEvidenceFrom(ctx, date, s.illnessLoadForDate(ctx, date, s.reportTZLocationContext(ctx)))
}

func (s *DB) sustainedHRLoadEvidenceFrom(ctx context.Context, date string, load illnessLoad) *health.MetricEvidenceInput {
	value, state := load.value, load.state
	switch state {
	case "stale":
		// Coverage gap or day still accruing: the stored 0 means "not
		// measured", not "normal". Never classifiable as ok.
		return &health.MetricEvidenceInput{Metric: "sustained_hr_load", Method: "sustained_hr_load_z", Status: "stale", ActivityContext: "unknown"}
	case "ok":
		return &health.MetricEvidenceInput{
			Metric: "sustained_hr_load", Value: value, Unit: "z-hours",
			Method: "sustained_hr_load_z", Status: "ok", ActivityContext: s.activityContextForDate(ctx, date),
		}
	}
	return &health.MetricEvidenceInput{Metric: "sustained_hr_load", Method: "sustained_hr_load_z", Status: "missing", ActivityContext: "unknown"}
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

// illnessLoadWindow resolves the loads for date and the days before it once.
func (s *DB) illnessLoadWindow(ctx context.Context, date string, days int, loc *time.Location) map[string]illnessLoad {
	out := make(map[string]illnessLoad, days)
	for i := 0; i < days; i++ {
		d := subtractDays(date, i)
		out[d] = s.illnessLoadForDate(ctx, d, loc)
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

func (s *DB) metricPointsDailyValue(ctx context.Context, date, metric string) (float64, bool) {
	agg := "AVG(qty)"
	if metric == "sleep_total" {
		agg = "SUM(qty)"
	}

	var v *float64
	err := s.pool.QueryRow(ctx, `
		SELECT `+agg+`
		  FROM metric_points
		 WHERE metric_name = $1
		   AND SUBSTRING(date,1,10) = $2
		   AND qty > 0
		   AND quality = 'ok'`, metric, date).Scan(&v)
	if err != nil || v == nil || !isFiniteFloat(*v) {
		return 0, false
	}
	return *v, true
}

type dailyBaselineRow struct {
	Date  string
	Value float64
}

// dailyScoreBaselineAged also reports the newest contributing day so callers
// can reject a stale baseline.
func (s *DB) dailyScoreBaselineAged(ctx context.Context, date, column string, days int) (avg, sd float64, n int, newest string, ok bool) {

	if days <= 0 {
		days = 30
	}
	samples, err := readDailyCatalogRows(ctx, s, `
        SELECT substring(date::text,1,10), `+column+`::float8 FROM %s AS daily_scores
        WHERE date >= $1 AND date < $2 AND `+column+` IS NOT NULL AND `+column+` > 0`,
		pgx.RowToStructByPos[dailyBaselineRow], subtractDays(date, days), date)
	if err != nil {
		return 0, 0, 0, "", false
	}
	var vals []float64
	for _, r := range samples {
		if isFiniteFloat(r.Value) {
			vals = append(vals, r.Value)
			if r.Date > newest {
				newest = r.Date
			}
		}
	}
	if len(vals) < 7 {
		return 0, 0, len(vals), newest, false
	}
	avg = avgFloat(vals)
	sd = stddevFloat(vals)
	if sd <= 0 {
		return avg, 0, len(vals), newest, false
	}
	return avg, sd, len(vals), newest, true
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

func (s *DB) activityContextForDate(ctx context.Context, date string) string {
	steps, stepsOK := s.dailyScoreValue(ctx, date, "steps")
	cal, calOK := s.dailyScoreValue(ctx, date, "calories")
	stepsBase := s.chronicAvgContext(ctx, date, "steps")
	calBase := s.chronicAvgContext(ctx, date, "calories")
	if !stepsOK && !calOK {
		return "unknown"
	}
	if (stepsOK && stepsBase > 0 && steps > stepsBase*1.25) || (calOK && calBase > 0 && cal > calBase*1.25) {
		return "high"
	}
	return "normal"
}

func (s *DB) objectiveIllnessPatternDays(ctx context.Context, current health.IllnessEvidenceInput, personalRHR *health.MetricEvidenceInput, loc *time.Location) int {
	days := 0
	// The current day uses the same already-read observations. Objective
	// support uses the personal RHR channel, even when stronger daily RHR
	// evidence is displayed in the briefing.
	if hasObjectiveIllnessPattern(current.RespiratoryRate, current.SpO2Average, personalRHR, current.HRV, current.WristTempDeviation) {
		days++
	}
	for i := 1; i < 3; i++ {
		date := subtractDays(current.Date, i)
		resp := s.respiratoryEvidence(ctx, date, loc)
		spo2 := s.dailyScoreMetricEvidence(ctx, date, "blood_oxygen_saturation", "spo2_avg", "%")
		rhr := s.channelMetricEvidence(ctx, date, ChannelHROvernight, "resting_heart_rate", "bpm", loc)
		hrv := s.channelMetricEvidence(ctx, date, ChannelHRV, "heart_rate_variability", "ms", loc)
		temp := s.channelMetricEvidence(ctx, date, ChannelTemp, "wrist_temperature", "degC", loc)
		if hasObjectiveIllnessPattern(resp, spo2, rhr, hrv, temp) {
			days++
		}
	}
	return days
}

func (s *DB) autonomicLoadPatternDays(ctx context.Context, date string, loads map[string]illnessLoad) int {
	days := 0
	for i := 0; i < autonomicPatternWindowDays; i++ {
		d := subtractDays(date, i)
		l, found := loads[d]
		if !found || l.state != "ok" || l.value < health.IllnessLoadStrong {
			continue
		}
		if s.activityContextForDate(ctx, d) != "normal" {
			continue
		}
		days++
	}
	return days
}

// freshStressFlags returns the stored stress flags, dropping illness_signature
// unless the temperature, respiration and HRV channel baselines it was built
// from are all fresh (status ok). The writer computes the flag from whatever
// baseline state exists, so a stored flag over stale baselines must not
// become high-confidence evidence next to stale metric signals.
func (s *DB) freshStressFlags(ctx context.Context, date string, hrv, temp *health.MetricEvidenceInput, loc *time.Location) []string {
	flags := s.stressFlagsForDate(ctx, date)
	has := false
	for _, f := range flags {
		if f == "illness_signature" {
			has = true
		}
	}
	if !has {
		return flags
	}
	resp := s.channelMetricEvidence(ctx, date, ChannelResp, "respiratory_rate", "br/min", loc)
	return dropStaleIllnessSignature(flags, temp, resp, hrv)
}

func dropStaleIllnessSignature(flags []string, channels ...*health.MetricEvidenceInput) []string {
	for _, c := range channels {
		if c == nil || c.Status != "ok" {
			out := make([]string, 0, len(flags))
			for _, f := range flags {
				if f != "illness_signature" {
					out = append(out, f)
				}
			}
			return out
		}
	}
	return flags
}

func hasObjectiveIllnessPattern(resp, spo2, rhr, hrv, temp *health.MetricEvidenceInput) bool {
	primary := metricHigh(resp, 1.5) || metricLow(spo2, -1.5) || spO2Drop(spo2, 0.7)
	support := metricHigh(rhr, 1.0) || metricLow(hrv, -1.0) || metricHigh(temp, 1.0)
	return primary && support
}

func metricHigh(in *health.MetricEvidenceInput, z float64) bool {
	return in != nil && in.Status == "ok" && in.ZScore >= z
}

func metricLow(in *health.MetricEvidenceInput, z float64) bool {
	return in != nil && in.Status == "ok" && in.ZScore <= z
}

func spO2Drop(in *health.MetricEvidenceInput, drop float64) bool {
	return in != nil && in.Status == "ok" && in.Baseline-in.Value >= drop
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
		sum += d * d
	}
	return math.Sqrt(sum / float64(len(vals)))
}
