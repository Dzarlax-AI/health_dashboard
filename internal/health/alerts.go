package health

import (
	"fmt"
	"math"
)

// alertMinRecentDays is the calendar coverage a 7-day alert window needs.
// The windows are the last 7 calendar days ending at LastDate (recent) and
// days 8–30 (baseline); a sparse metric can no longer pull weeks-old values
// into the "recent" mean. A majority of the week keeps dense data on the
// previous behaviour while a week with 1–3 readings stays silent.
const alertMinRecentDays = 4

// computeAlerts generates anomaly-based health alerts. These are NOT score
// components — they flag potential issues that warrant attention.
func computeAlerts(d RawMetrics, ls LangStrings) []Alert {
	var alerts []Alert

	// window splits a calendar-aligned series into the recent week and its
	// baseline. ok requires recent coverage and the same total history as
	// the readiness baseline (7 recent + 2 baseline days).
	window := func(legacy []float64, pick func(DailyHealthMetrics) *float64) (recent, baseline []float64, ok bool) {
		recent, baseline = splitAligned(alignedMetric(d, alignedWindowDays, legacy, pick))
		ok = len(recent) >= alertMinRecentDays && len(baseline) >= 2 && len(recent)+len(baseline) >= minBaseline+2
		return recent, baseline, ok
	}

	// Respiratory rate anomaly: >2 SD from baseline signals possible illness
	// or autonomic stress (Mishra et al. 2024, JMIR).
	if recent, baseline, ok := window(d.Resp, func(r DailyHealthMetrics) *float64 { return r.Resp }); ok {
		baselineAvg := avg(baseline)
		baselineSD := stddev(baseline)
		if baselineSD > 0 && math.Abs(avg(recent)-baselineAvg) > 2*baselineSD {
			alerts = append(alerts, Alert{
				Text:     ls["alert_rr_anomaly"],
				Severity: "warning",
				Metric:   "respiratory_rate",
			})
		}
	}

	// Wrist temperature anomaly: >2 SD from baseline may indicate fever,
	// inflammation, or hormonal changes (Fuller et al. 2024, Sensors).
	if recent, baseline, ok := window(d.WristTemp, func(r DailyHealthMetrics) *float64 { return r.WristTemp }); ok {
		baselineAvg := avg(baseline)
		baselineSD := stddev(baseline)
		if baselineSD > 0 && math.Abs(avg(recent)-baselineAvg) > 2*baselineSD {
			alerts = append(alerts, Alert{
				Text:     ls["alert_wrist_temp_anomaly"],
				Severity: "warning",
				Metric:   "wrist_temperature",
			})
		}
	}

	// HRV coefficient of variation: CV >15% over the last 7 calendar days
	// suggests autonomic instability or overreaching (Plews et al. 2012,
	// 2014).
	recentHRV, _ := splitAligned(alignedMetric(d, alignedWindowDays, d.HRV, func(r DailyHealthMetrics) *float64 { return r.HRV }))
	if len(recentHRV) >= alertMinRecentDays {
		recentAvg := avg(recentHRV)
		recentSD := stddev(recentHRV)
		if recentAvg > 0 {
			cv := recentSD / recentAvg * 100
			if cv > 15 {
				alerts = append(alerts, Alert{
					Text:     fmt.Sprintf(ls["alert_hrv_cv_high"], cv),
					Severity: "warning",
					Metric:   "hrv_cv",
				})
			}
		}
	}

	return alerts
}
