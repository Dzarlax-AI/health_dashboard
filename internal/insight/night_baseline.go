package insight

import (
	"time"

	"health-receiver/internal/health"
)

// NightBaseline is the readiness night baseline of one monitor key for one tile day, as the
// insight_day/7 receipt carries it (science audit, stage 5). It is health.BuildNightBaseline for that
// wake date (nights D-29..D-7 of the cohort of the night of D, at least 7 of them, HRV on the ln
// scale with the ln(1.05) spread floor, heart rate in bpm with the 1 bpm floor), reduced to the
// estimator readiness uses (formula 5/6: mean and population SD, NightEstimatorMeanSD). dbt judges the
// night value against Center +/- max(z * Spread, min_delta) on Scale; it never rebuilds the baseline,
// so the monitor and readiness cannot diverge.
type NightBaseline struct {
	Scale     string   `json:"scale"`     // "ln" (HRV: Center and Spread in ln(ms)) or "linear" (bpm)
	Estimator string   `json:"estimator"` // "mean_sd"
	N         int      `json:"n"`         // baseline nights of the cohort
	Center    *float64 `json:"center"`    // nil unless the baseline is usable (Reason == "")
	Spread    *float64 `json:"spread"`    // floored SD, nil unless usable
	Cohort    string   `json:"cohort,omitempty"`
	Reason    string   `json:"reason,omitempty"` // "", "no_observation" or "cohort_warming"
}

// NightBaselineKeys maps the monitor keys judged against the night baseline (insight_day/7) to their
// night channel.
var NightBaselineKeys = map[string]string{"resting_hr": health.NightChannelHR, "hrv": health.NightChannelHRV}

// NightBaselineDays is how many tile days, counted back from the receipt day, carry a baseline: the
// receipt day, the day before (the findings judge yesterday too) and the day before that (the judged
// row of yesterday while the receipt day's night is provisional).
const NightBaselineDays = 3

// NightBaselineFrom converts a shared night baseline into the receipt form. Center and Spread keep full
// precision (Go's shortest float encoding is deterministic, so the hash is stable): rounding the ln center
// would move the ms bounds off min_delta and could flip a value that sits exactly on a bound.
func NightBaselineFrom(b health.NightBaseline) NightBaseline {
	out := NightBaseline{Scale: b.Scale, Estimator: health.NightEstimatorMeanSD, N: b.N, Cohort: b.Cohort, Reason: b.Reason}
	if b.Reason == "" {
		center, spread := b.Mean, b.SD
		out.Center, out.Spread = &center, &spread
	}
	return out
}

// NightBaselines builds the night_baselines block of an insight_day/7 receipt for the receipt day day:
// key -> tile date -> baseline, for the keys of NightBaselineKeys and the NightBaselineDays tile days.
// baseline returns the shared baseline of a channel for a wake date (storage.NightSeries.Baseline).
func NightBaselines(day time.Time, baseline func(date, channel string) health.NightBaseline) map[string]map[string]NightBaseline {
	out := map[string]map[string]NightBaseline{}
	for key, channel := range NightBaselineKeys {
		days := map[string]NightBaseline{}
		for age := 0; age < NightBaselineDays; age++ {
			date := day.AddDate(0, 0, -age).Format(time.DateOnly)
			days[date] = NightBaselineFrom(baseline(date, channel))
		}
		out[key] = days
	}
	return out
}
