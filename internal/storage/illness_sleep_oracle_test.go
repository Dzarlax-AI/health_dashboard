package storage

import (
	"time"

	"health-receiver/internal/health"
)

// The Go sleep-disruption evidence of a published night, the oracle of the
// `sleep` key of illness_channels_v1 (illness_build_parity_test.go). Serving
// evaluates the macro; never call this from non-test code.

func dailyBaselineFresh(date, newest string) bool {
	d, err1 := time.Parse(isoDate, date)
	nw, err2 := time.Parse(isoDate, newest)
	if err1 != nil || err2 != nil {
		return false
	}
	return d.Sub(nw) <= baselineStaleAge
}

func localShadowSleepDisruption(date string, current *float64, baseline sleepBaseline) *health.MetricEvidenceInput {
	e := &health.MetricEvidenceInput{Metric: "sleep_total", Unit: "hr", Method: "daily_scores_mean_std:" + illnessSleepMethodSuffix, Status: "missing"}
	if current == nil {
		return e
	}
	e.Value = *current
	if len(baseline.Values) >= 7 {
		if sd := stddevFloat(baseline.Values); sd > 0 {
			e.Status = "ok"
			// Same §4.1 freshness bound as every other illness estimator.
			if baseline.Newest != "" && !dailyBaselineFresh(date, baseline.Newest) {
				e.Status = "stale"
			}
			e.Baseline = avgFloat(baseline.Values)
			e.ZScore = (e.Value - e.Baseline) / sd
			return e
		}
	}
	if len(baseline.Values) > 0 {
		e.Status = "warmup"
	}
	return e
}
