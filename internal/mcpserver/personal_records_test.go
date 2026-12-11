package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"health-receiver/internal/storage"
)

// Science audit stage 7 (baselines F26): get_personal_records names the extremes max/min. best/worst (best = max)
// remain only for metrics whose catalog good_direction is higher_better.
func TestPersonalRecordsUseNeutralLabelsWhereHigherIsNotBetter(t *testing.T) {
	rec := storage.MCPRecord{MaxValue: 70, MaxDate: "2026-01-02", MinValue: 48, MinDate: "2026-01-05"}
	for _, tc := range []struct {
		metric, direction string
		best              bool
	}{
		{"heart_rate_variability", "higher_better", true},
		{"step_count", "higher_better", true},
		{"resting_heart_rate", "lower_better", false},
		{"sleep_awake", "lower_better", false},
		{"respiratory_rate", "target_band", false},
		{"sleep_total", "target_band", false},
		{"body_mass", "neutral", false},
		{"not_in_catalog_metric", "", false},
	} {
		got := newPersonalRecord(tc.metric, rec)
		if got.MaxValue != 70 || got.MaxDate != "2026-01-02" || got.MinValue != 48 || got.MinDate != "2026-01-05" {
			t.Fatalf("%s: extremes %+v", tc.metric, got)
		}
		if got.GoodDirection != tc.direction {
			t.Fatalf("%s: good_direction %q, want %q", tc.metric, got.GoodDirection, tc.direction)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		hasBest := strings.Contains(string(raw), `"best_value"`) || strings.Contains(string(raw), `"worst_value"`)
		if hasBest != tc.best {
			t.Fatalf("%s: best/worst present %v, want %v: %s", tc.metric, hasBest, tc.best, raw)
		}
		if tc.best && (*got.BestValue != 70 || got.BestDate != "2026-01-02" || *got.WorstValue != 48 || got.WorstDate != "2026-01-05") {
			t.Fatalf("%s: best must be the maximum for higher_better: %s", tc.metric, raw)
		}
	}
}
