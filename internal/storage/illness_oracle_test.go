package storage

import (
	"health-receiver/internal/health"
)

// Reference implementation of the illness estimator stage (channel and daily
// z-scores, estimator choice, objective pattern, stale-signature drop). The
// live path is the dbt macros illness_channels_v1, illness_pattern_days_v1 and
// illness_stress_flags_v1; parity tests compare them with this oracle.
// Never call it from non-test code.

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
