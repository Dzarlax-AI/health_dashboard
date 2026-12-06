package health

import (
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

func TestNewHealthKitKeysHaveQualityRanges(t *testing.T) {
	ranges := map[string][2]float64{
		"breathing_disturbances":         {0, 120},
		"workout_effort_score":           {0, 10},
		"estimated_workout_effort_score": {0, 10},
		"basal_body_temperature":         {34, 39},
		"menstrual_flow":                 {0, 3},
		"menstrual_cycle_start":          {0, 1},
		"intermenstrual_bleeding":        {0, 1},
		"ovulation_test_result":          {0, 2},
		"symptom_headache":               {0, 3},
		"mood_valence":                   {-1, 1},
		"mood_valence_daily":             {-1, 1},
	}
	for key, want := range ranges {
		low, high, ok := QualityRange(key)
		if !ok || low != want[0] || high != want[1] {
			t.Errorf("%s range = %v..%v (%v), want %v", key, low, high, ok, want)
		}
		if IsImpossible(key, want[0]) || IsImpossible(key, want[1]) {
			t.Errorf("%s rejects its own bounds", key)
		}
		if !IsImpossible(key, want[1]+0.5) || !IsImpossible(key, want[0]-0.5) {
			t.Errorf("%s accepts values outside %v", key, want)
		}
	}
	if IsImpossible("mood_valence", -0.7) {
		t.Fatal("negative valence is a valid reading")
	}
}

// Every live key the catalog adds for categories and State of Mind must be
// range-checked, so a future catalog entry cannot ship without a range.
func TestEveryCategoryAndStateOfMindLiveKeyHasARange(t *testing.T) {
	for key, row := range dbtmetrics.HealthKitLiveQuantities() {
		if row.LiveGrain != "event_start" && !isStateOfMind(key) {
			continue
		}
		if _, _, ok := QualityRange(key); !ok {
			t.Errorf("%s has no quality range", key)
		}
	}
}

func isStateOfMind(key string) bool { return key == "mood_valence" || key == "mood_valence_daily" }
