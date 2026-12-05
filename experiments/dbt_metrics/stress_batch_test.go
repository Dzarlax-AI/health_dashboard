package dbtmetrics

import (
	"os"
	"strings"
	"testing"
)

// The single-day statement is unchanged by the batch helper.
func TestBriefingStressSignalsSQLUnchanged(t *testing.T) {
	want, err := os.ReadFile("testdata/briefing_stress_signals_single.sql")
	if err != nil {
		t.Fatal(err)
	}
	if got := BriefingStressSignalsSQL(); got != string(want) {
		t.Fatal("BriefingStressSignalsSQL changed")
	}
	batch := BriefingStressSignalsBatchSQL("inputs")
	if !strings.HasPrefix(batch, "select i.n, signals.load,") || !strings.Contains(batch, "from inputs i cross join lateral (") {
		t.Fatalf("unexpected batch SQL: %s", batch[:120])
	}
}
