package storage

import (
	"os"
	"strings"
	"testing"
)

func TestHDBTServingPinsGoAggregateIdentity(t *testing.T) {
	const expected = "sha256:871c4ae0b5210287376bf2426faab2d3d885b2bad4eeb26c292d0dc32633cf40"
	if checksum := AggregateContractChecksum(); checksum != expected || AggregateContractVersion != "10" {
		t.Fatalf("Go writer identity changed to %s / %s", AggregateContractVersion, checksum)
	}
}

func TestHDBTWorkerPinsTenantContract(t *testing.T) {
	script, err := os.ReadFile("../../experiments/dbt_metrics/scripts/tenant_aggregate_worker.py")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), `SCHEMA_CHECKSUM = "`+SchemaContractChecksum()+`"`) {
		t.Fatal("worker must require the backend tenant schema contract checksum")
	}
}
