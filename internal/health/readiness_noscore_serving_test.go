package health

import (
	"encoding/json"
	"testing"
)

// Formula 4 scores over the components present: a missing same-day component
// with a score is data still arriving, not a missing score.
func TestReadinessServingScoredWithMissingComponentIsAccruing(t *testing.T) {
	components := []ReadinessComponentSummary{
		{Metric: "heart_rate_variability", Freshness: ReadinessFreshnessMissing},
		{Metric: "resting_heart_rate", Present: true, Freshness: ReadinessFreshnessOK},
		{Metric: "sleep_total", Present: true, Freshness: ReadinessFreshnessOK},
	}
	if got := readinessServingState(ReadinessConfidenceFinal, "", components).Status; got != ReadinessServingDataAccruing {
		t.Fatalf("scored day with a missing component: status %q, want %q", got, ReadinessServingDataAccruing)
	}
	for _, reason := range []string{ReadinessStatusNoComponents, ReadinessStatusInsufficientComponents} {
		if got := readinessServingState(ReadinessConfidenceFinal, reason, components).Status; got != ReadinessServingMissing {
			t.Fatalf("%s: status %q, want missing", reason, got)
		}
	}
}

func TestDecisionReadinessTreatsNoScoreAsNeutral(t *testing.T) {
	b := &BriefingResponse{ReadinessToday: 0, ReadinessCapReason: ReadinessStatusNoComponents}
	if got := DecisionReadiness(b); got != 70 {
		t.Fatalf("no score: decision readiness %d, want 70", got)
	}
	b = &BriefingResponse{ReadinessToday: 42}
	if got := DecisionReadiness(b); got != 42 {
		t.Fatalf("scored: decision readiness %d, want 42", got)
	}
}

// The released iOS app shows recovery_pct when the key is present and falls
// back to readiness_latest only when it is absent: a no-score day must not
// send the score keys at all (a 0 would read as a measured score).
func TestNoScoreBriefingJSONOmitsTodayScoreKeys(t *testing.T) {
	p := &ReadinessProjection{Status: ReadinessStatusInsufficientComponents, ComponentsPresent: []string{"hrv"}, PresentWeight: 0.4}
	resp := noScoreBriefing(RawMetrics{LastDate: "2026-12-08"}, p, nil, nil, nil, GetStrings("en"))
	resp.ReadinessLatest = &DatedValue{Value: 72, Date: "2026-12-06"}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"recovery_pct", "readiness_today", "readiness_today_band", "readiness_today_label"} {
		if v, ok := m[key]; ok {
			t.Errorf("no-score briefing sends %s=%v", key, v)
		}
	}
	if _, ok := m["readiness_latest"]; !ok {
		t.Error("no-score briefing lost readiness_latest")
	}
	scored := &BriefingResponse{RecoveryPct: 64, ReadinessToday: 64, ReadinessTodayBand: "good", ReadinessTodayLabel: "Good"}
	raw, _ = json.Marshal(scored)
	m = map[string]any{}
	_ = json.Unmarshal(raw, &m)
	for _, key := range []string{"recovery_pct", "readiness_today", "readiness_today_band", "readiness_today_label"} {
		if _, ok := m[key]; !ok {
			t.Errorf("scored briefing misses %s", key)
		}
	}
}
