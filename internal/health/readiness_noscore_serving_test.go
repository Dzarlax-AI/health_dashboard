package health

import "testing"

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
