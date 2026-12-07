package storage

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestMaintenanceTimerPhaseAndRunLines(t *testing.T) {
	var lines []string
	clock := time.Unix(1000, 0)
	timer := &maintenanceTimer{
		now:      func() time.Time { return clock },
		logf:     func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) },
		identity: "sha256:test",
		started:  clock,
	}
	start := clock
	clock = clock.Add(2 * time.Second)
	timer.unit("aggregates", 1, start, 300*time.Millisecond, false)
	start = clock
	clock = clock.Add(3 * time.Second)
	timer.unit("aggregates", 0, start, 900*time.Millisecond, true) // rolled back
	start = clock
	clock = clock.Add(time.Second)
	timer.unit("aggregates", 1, start, 100*time.Millisecond, false)
	start = clock
	clock = clock.Add(4 * time.Second)
	timer.unit("baseline", 32, start, 1500*time.Millisecond, false)
	timer.finish("ok")

	want := []string{
		"cache_maintenance_phase phase=aggregates dates=2 units=3 seconds=6.000 retries=1 longest_gate_hold_ms=900",
		"cache_maintenance_phase phase=baseline dates=32 units=1 seconds=4.000 retries=0 longest_gate_hold_ms=1500",
		"cache_maintenance_run identity=sha256:test result=ok seconds=10.000 phases=2 retries=1 longest_gate_hold_ms=1500",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}
