package storage

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"health-receiver/internal/health"
)

func TestLatestValuesTimesOnlyExecutedReads(t *testing.T) {
	db := &DB{pool: failingPool{queryErr: errInjected, queryRowEr: pgx.ErrNoRows}}
	for _, tc := range []struct {
		name    string
		serving *health.ReadinessServingState
		history bool
	}{
		{name: "served", serving: &health.ReadinessServingState{Status: "ready"}},
		{name: "history miss", history: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			timings := &StageTimings{}
			response := &health.BriefingResponse{
				Date: "2026-12-10", ReadinessServing: tc.serving, EnergyBank: &health.EnergyBank{},
			}
			db.AttachLatestValues(WithStageTimings(t.Context(), timings), response)
			got := map[string]int{}
			for _, entry := range timings.Entries() {
				got[entry.Name] = entry.Count
			}
			if got["latest_values_settings"] != 1 || got["latest_values_energy"] != 0 || got["readiness_history_score"] != 0 {
				t.Errorf("unexpected settings, energy or score timings: %v", got)
			}
			for _, stage := range []string{"readiness_history_rollout", "readiness_history_cache"} {
				if (got[stage] == 1) != tc.history {
					t.Errorf("%s count = %d for %s", stage, got[stage], tc.name)
				}
			}
			// A failed read of the stored scores is an error, not a reason to score the days without the caps.
			if got["readiness_history_rebuild"] != 0 {
				t.Errorf("a failed read rebuilt the history: %v", got)
			}
		})
	}
}

func TestLatestValuesHeldEnergyKeepsOriginalDay(t *testing.T) {
	db := &DB{pool: failingPool{queryErr: errInjected, queryRowEr: pgx.ErrNoRows}}
	b := &health.BriefingResponse{Date: "2026-12-07", ReadinessServing: &health.ReadinessServingState{Status: "fresh"},
		EnergyBank: &health.EnergyBank{Current: 44, ValueDate: "2026-12-05", Flags: []string{"missing_sleep_input"}}}
	db.AttachLatestValues(t.Context(), b)
	if b.EnergyLatest == nil || b.EnergyLatest.Date != "2026-12-05" || b.EnergyLatest.Value != 44 {
		t.Fatalf("held value: %+v", b.EnergyLatest)
	}
}
