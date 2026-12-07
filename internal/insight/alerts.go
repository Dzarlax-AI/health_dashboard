package insight

import "health-receiver/internal/health"

// weekShiftMetric maps the week-shift findings of insight_day (policy
// week_shift) to the metric name the briefing's alerts carry.
var weekShiftMetric = map[string]string{
	"respiratory_rate_week_shift": "respiratory_rate",
	"wrist_temp_week_shift":       "wrist_temperature",
}

// IsWeekShift says whether a finding key is a week shift of breathing or wrist
// temperature: the finding that replaced the former briefing alert.
func IsWeekShift(key string) bool {
	_, ok := weekShiftMetric[key]
	return ok
}

// Alerts lists the week-shift findings of the view as briefing alerts, so the
// clients that read BriefingResponse.Alerts keep their text and order. Cards
// come first, then the chronic lines (same text), then the week shifts the
// card limit omitted (an alert is never dropped for lack of a card slot);
// every alert is a warning.
func (v *View) Alerts() []health.Alert {
	if v == nil {
		return nil
	}
	var out []health.Alert
	for _, list := range [][]health.InsightFinding{v.Findings, v.Lines, v.omittedShifts} {
		for _, f := range list {
			if metric, ok := weekShiftMetric[f.Key]; ok && f.Text != "" {
				out = append(out, health.Alert{Text: f.Text, Severity: "warning", Metric: metric})
			}
		}
	}
	return out
}
