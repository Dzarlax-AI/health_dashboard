package health

import "testing"

// A day without a readiness score is served as missing: no 0 and no neutral value. The client
// shows ReadinessLatest (the newest scored value with its date) for such a day.
func TestNoScoreBriefingIsMissingWithoutZero(t *testing.T) {
	for _, status := range []string{ReadinessStatusNoComponents, ReadinessStatusInsufficientComponents} {
		p := &ReadinessProjection{Status: status, ComponentsPresent: []string{"hrv"}, PresentWeight: 0.4}
		if p.HasScore() {
			t.Fatalf("%s must not carry a score", status)
		}
		resp := readinessBriefingWithQuality(RawMetrics{LastDate: "2026-03-02"}, GetStrings("en"), p, nil, nil)
		if resp.ReadinessServing == nil || resp.ReadinessServing.Status != ReadinessServingMissing || resp.ReadinessServing.Reason != status {
			t.Fatalf("%s: serving = %+v, want missing with the reason", status, resp.ReadinessServing)
		}
		if resp.ReadinessToday != 0 || resp.ReadinessBand != "" {
			t.Fatalf("%s: a score leaked into the response: %+v", status, resp)
		}
		if resp.ReadinessPresentWeight == nil || len(resp.ReadinessComponentsPresent) != 1 {
			t.Fatalf("%s: component information missing", status)
		}
	}
}
