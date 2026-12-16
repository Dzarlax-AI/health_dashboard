package storage

import (
	"os"
	"strings"
	"testing"
)

func TestHDBTServingPinsGoAggregateIdentity(t *testing.T) {
	const expected = "sha256:5a72d497905a8cd91e744ffa7de31f164524c50dd9b9be63b35413f7e762c3ee"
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
