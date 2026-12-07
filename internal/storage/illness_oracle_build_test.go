package storage

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"health-receiver/internal/health"
)

// The previous Go evidence builder, kept as the oracle for the end-to-end
// parity test (illness_build_parity_test.go). Never call it from non-test code.

func (s *DB) oracleBuildIllnessEvidenceInput(ctx context.Context, date string, checkin *health.SubjectiveCheckinSummary, sleep *health.MetricEvidenceInput) health.IllnessEvidenceInput {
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
