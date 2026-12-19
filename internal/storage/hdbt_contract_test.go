package storage

import (
	"os"
	"strings"
	"testing"
)

func TestHDBTServingPinsGoAggregateIdentity(t *testing.T) {
	const expected = "sha256:0bc62a7a9cc29ca3e8ba64561de455559de649eda3d8e87693b080245ed578dd"
	if checksum := AggregateContractChecksum(); checksum != expected || AggregateContractVersion != "9" {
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
