package api

import (
	"encoding/json"
	"strings"
	"testing"

	"health-receiver/internal/health"
)

// provenance is optional: it appears when the answering path records it and is
// omitted otherwise, so existing clients see the same JSON as before.
func TestReadinessHistoryProvenanceIsOptional(t *testing.T) {
	points := []health.ReadinessPoint{{Date: "2026-03-31", Score: 70}}
	dbt, err := json.Marshal(ReadinessHistoryResponse{Points: points, Provenance: "dbt"})
	if err != nil || !strings.Contains(string(dbt), `"provenance":"dbt"`) {
		t.Fatalf("dbt envelope %s: %v", dbt, err)
	}
	plain, err := json.Marshal(ReadinessHistoryResponse{Points: points})
	if err != nil || strings.Contains(string(plain), "provenance") {
		t.Fatalf("unset provenance must be omitted: %s: %v", plain, err)
	}
}

func TestMetricQuantityProvenanceIsOptional(t *testing.T) {
	with, err := json.Marshal(MetricQuantityResponse{Metric: "step_count", Bucket: "day", Agg: "SUM", Provenance: "dbt"})
	if err != nil || !strings.Contains(string(with), `"provenance":"dbt"`) {
		t.Fatalf("dbt quantity %s: %v", with, err)
	}
	without, err := json.Marshal(MetricQuantityResponse{Metric: "active_energy", Bucket: "day", Agg: "SUM"})
	if err != nil || strings.Contains(string(without), "provenance") {
		t.Fatalf("unset quantity provenance must be omitted: %s: %v", without, err)
	}
}
