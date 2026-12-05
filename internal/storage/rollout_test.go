package storage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServingTraceDerivesPathFromDates(t *testing.T) {
	var nilTrace *ServingTrace
	nilTrace.Mark("2026-01-01", ServingPathServed) // a nil trace ignores marks

	trace := &ServingTrace{Node: RolloutNodeSleep, Path: ServingPathLegacy}
	if trace.Path != ServingPathLegacy || len(trace.Dates) != 0 {
		t.Fatalf("unmarked trace: %+v", trace)
	}
	trace.Mark("2026-01-01", ServingPathProjection)
	trace.Mark("2026-01-02", ServingPathProjection)
	if trace.Path != ServingPathProjection {
		t.Fatalf("one path = %s", trace.Path)
	}
	trace.Mark("2026-01-03", ServingPathLegacy)
	if trace.Path != ServingPathMixed || trace.Dates["2026-01-01"] != ServingPathProjection || trace.Dates["2026-01-03"] != ServingPathLegacy {
		t.Fatalf("two paths: %+v", trace)
	}
	if got := derivedServingPath(map[string]ServingPath{"d": ServingPathServed}); got != ServingPathServed {
		t.Fatalf("served = %s", got)
	}
}

func TestSwitchRolloutRejectsUnknownNode(t *testing.T) {
	db := &DB{}
	if _, err := db.SwitchRollout(context.Background(), RolloutNode("energy"), [16]byte{}, "", "", "", true); !errors.Is(err, ErrUnknownRolloutNode) {
		t.Fatalf("SwitchRollout: %v", err)
	}
	if _, err := db.AuditRollout(context.Background(), RolloutNode("energy"), [16]byte{}, "", ""); !errors.Is(err, ErrUnknownRolloutNode) {
		t.Fatalf("AuditRollout: %v", err)
	}
	if rolloutProducers[RolloutNodeSleep].Node() != RolloutNodeSleep {
		t.Fatal("the sleep producer is not registered")
	}
}

// Production entry points switch only through SwitchRollout. Tests under cmd/
// keep the compatible SwitchSleepRollout wrapper and are not scanned.
func TestProductionCommandsDoNotCallSwitchSleepRollout(t *testing.T) {
	root := filepath.Join("..", "..", "cmd")
	scanned := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		scanned++
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(raw), "SwitchSleepRollout") {
			t.Errorf("%s calls SwitchSleepRollout; use SwitchRollout", path)
		}
		return nil
	})
	if err != nil || scanned == 0 {
		t.Fatalf("scanned %d files: %v", scanned, err)
	}
}
