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
		rebuild bool
	}{
		{name: "served", serving: &health.ReadinessServingState{Status: "ready"}},
		{name: "history miss", rebuild: true},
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
			for _, stage := range []string{"readiness_history_rollout", "readiness_history_cache", "readiness_history_rebuild"} {
				if (got[stage] == 1) != tc.rebuild {
					t.Errorf("%s count = %d for %s", stage, got[stage], tc.name)
				}
			}
		})
	}
}
