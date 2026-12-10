package storage

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// maintenanceArm seeds the fixture and runs the whole identity runner with the
// given lane count. hook (optional) is installed as repairUnitHook for the run.
// It returns the compared outputs, the final journal and the run's error.
func maintenanceArm(t *testing.T, lanes int, hook func(context.Context, string, string, string) error, after func(db *DB)) (map[string][]string, CacheMaintenanceState, error) {
	t.Helper()
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, repairFixtureFrom, repairFixtureTo)
	db.SetRepairParallelism(lanes)
	defer db.SetRepairParallelism(0)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	restore := func() {}
	if hook != nil {
		restore = installRepairHook(hook)
	}
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	restore()
	state, lerr := db.LoadCacheMaintenance(ctx)
	if lerr != nil {
		t.Fatal(lerr)
	}
	if after != nil {
		after(db)
	}
	if err != nil {
		return nil, state, err
	}
	return phaseOutputs(t, db), state, nil
}

var (
	maintenanceOracleOnce sync.Once
	maintenanceOracleOut  map[string][]string
)

// maintenanceOracle is the sequential full run (parallelism 1), computed once.
func maintenanceOracle(t *testing.T) map[string][]string {
	t.Helper()
	maintenanceOracleOnce.Do(func() {
		out, state, err := maintenanceArm(t, 1, nil, nil)
		if err != nil {
			t.Fatalf("sequential maintenance: %v", err)
		}
		if state.CompletedIdentity != CacheMaintenanceIdentity() {
			t.Fatalf("sequential maintenance did not certify the identity: %+v", state)
		}
		maintenanceOracleOut = out
	})
	if maintenanceOracleOut == nil {
		t.Skip("sequential maintenance oracle unavailable")
	}
	return maintenanceOracleOut
}

func TestMaintenanceParallelLanesMatchSequential(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	want := maintenanceOracle(t)
	probe := &overlapProbe{need: 2}
	got, state, err := maintenanceArm(t, 3, probe.hook(nil), nil)
	if err != nil {
		t.Fatalf("parallel maintenance: %v", err)
	}
	if probe.maxActive() < 2 {
		t.Fatalf("lanes never overlapped (max concurrent units %d)", probe.maxActive())
	}
	if probe.maxActive() > 3 {
		t.Fatalf("max concurrent units %d exceeds the bound 3", probe.maxActive())
	}
	if state.CompletedIdentity != CacheMaintenanceIdentity() || state.TargetIdentity != "" {
		t.Fatalf("parallel maintenance left the journal %+v", state)
	}
	comparePhaseOutputs(t, "parallel maintenance", want, got)
}

// A failing lane leaves the journal at the start of the first post-aggregate
// phase (a valid sequential state); the next run completes and matches the
// sequential result.
func TestMaintenanceParallelLaneErrorKeepsCursorAndRerunMatches(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	want := maintenanceOracle(t)
	boom := errors.New("injected maintenance lane failure")
	var rerun map[string][]string
	var after CacheMaintenanceState
	_, failed, err := maintenanceArm(t, 3, func(ctx context.Context, phase, date, last string) error {
		if phase == "chronic" {
			return boom
		}
		return nil
	}, func(db *DB) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		if rerr := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil }); rerr != nil {
			t.Errorf("rerun after lane error: %v", rerr)
			return
		}
		var lerr error
		if after, lerr = db.LoadCacheMaintenance(ctx); lerr != nil {
			t.Error(lerr)
			return
		}
		rerun = phaseOutputs(t, db)
	})
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "maintenance chronic") {
		t.Fatalf("error = %v, want the chronic lane's wrapped failure", err)
	}
	if failed.Phase != CacheMaintenancePhaseBaseline || failed.NextDate != failed.FromDate || failed.TargetIdentity == "" {
		t.Fatalf("journal after the lane error = phase %q next %q from %q target %q; want baseline at its start",
			failed.Phase, failed.NextDate, failed.FromDate, failed.TargetIdentity)
	}
	if rerun == nil {
		t.Fatal("rerun did not produce outputs")
	}
	if after.CompletedIdentity != CacheMaintenanceIdentity() || after.TargetIdentity != "" {
		t.Fatalf("rerun left the journal %+v", after)
	}
	comparePhaseOutputs(t, "rerun after maintenance lane error", want, rerun)
}

// A taken process permit runs the phases sequentially without waiting.
func TestMaintenanceTakenPermitRunsSequentially(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	want := maintenanceOracle(t)
	if !repairParallelProcess.CompareAndSwap(false, true) {
		t.Fatal("process permit already taken")
	}
	defer repairParallelProcess.Store(false)
	probe := &overlapProbe{}
	got, _, err := maintenanceArm(t, 3, probe.hook(nil), nil)
	if err != nil {
		t.Fatalf("maintenance with a taken permit: %v", err)
	}
	if probe.maxActive() != 0 {
		// The sequential runner does not call repairUnitHook at all.
		t.Fatalf("lane units ran (%d) although the permit was taken", probe.maxActive())
	}
	comparePhaseOutputs(t, "taken permit", want, got)
}

// A selection that disappears while the lanes run must not certify the
// phases the lanes skipped: they run again with the full set.
func TestMaintenanceParallelSelectionLostDuringLanesRunsSkippedPhases(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	f, cleanup := newPhaseFixture(t)
	defer cleanup()
	ctx := context.Background()
	defer withVersionBump(t, func(v *cacheMaintenanceVersions) { v.Recovery[0]++ })()
	f.restore(t, true)
	state, err := f.db.BeginCacheMaintenance(ctx, state0From(t, f), state0To(t, f))
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != "recovery" {
		t.Fatalf("not selective: %q", state.Phase)
	}
	f.db.SetRepairParallelism(3)
	defer f.db.SetRepairParallelism(0)
	var (
		mu   sync.Mutex
		ran  = map[string]bool{}
		once sync.Once
	)
	restore := installRepairHook(func(ctx context.Context, phase, _, _ string) error {
		mu.Lock()
		ran[phase] = true
		mu.Unlock()
		var derr error
		once.Do(func() {
			_, derr = f.db.pool.Exec(ctx, `DELETE FROM settings WHERE key = $1`, cacheMaintenancePhasesSettingKey)
		})
		return derr
	})
	err = f.db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	restore()
	if err != nil {
		t.Fatalf("RunCacheMaintenance: %v", err)
	}
	for _, p := range []string{"passive", "acute", "derived"} {
		if !ran[p] {
			t.Errorf("phase %s never ran after the selection was lost (ran %v)", p, ran)
		}
	}
	after, err := f.db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.TargetIdentity != "" || after.CompletedIdentity != CacheMaintenanceIdentity() {
		t.Fatalf("journal not certified: %+v", after)
	}
}
