package storage

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	repairFixtureFrom = "2024-01-01"
	repairFixtureTo   = "2024-12-31"
)

var repairAffected = []string{"2024-09-12", "2024-10-30"}

func repairToday() time.Time { return time.Date(2024, 12, 31, 0, 0, 0, 0, time.UTC) }

// repairArm seeds the fixture, runs the maintenance once, wipes the repaired
// region and runs RepairHistoricalDependencies with the given lane count.
// setup (optional) installs hooks/permits and returns the undo; it may also
// return a final step through after, run before the DB is released.
// It returns the compared outputs and the repair's error.
func repairArm(t *testing.T, lanes int, setup func(db *DB) func(), after func(db *DB)) (map[string][]string, error) {
	t.Helper()
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, repairFixtureFrom, repairFixtureTo)
	runFullMaintenance(t, db)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	for _, q := range []string{
		`UPDATE daily_scores SET readiness = NULL, score_version = NULL WHERE date >= '2024-08-01'`,
		`DELETE FROM target_snapshots WHERE date >= '2024-08-01'`,
		`DELETE FROM feature_snapshots WHERE date >= '2024-08-01'`,
		`DELETE FROM naive_baselines WHERE date >= '2024-08-01'`,
		`DELETE FROM energy_snapshots WHERE date >= '2024-08-01' AND 'backfilled'=ANY(flags)`,
		`DELETE FROM hdbt_decision_inputs`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	db.SetRepairParallelism(lanes)
	defer db.SetRepairParallelism(0)
	undo := func() {}
	if setup != nil {
		undo = setup(db)
	}
	err := db.RepairHistoricalDependencies(ctx, repairAffected, "Europe/Belgrade", repairToday())
	undo()
	if after != nil {
		after(db)
	}
	if err != nil {
		return nil, err
	}
	return phaseOutputs(t, db), nil
}

var (
	repairOracleOnce sync.Once
	repairOracleOut  map[string][]string
)

// repairOracle is the sequential run (parallelism 1), computed once.
func repairOracle(t *testing.T) map[string][]string {
	t.Helper()
	repairOracleOnce.Do(func() {
		out, err := repairArm(t, 1, nil, nil)
		if err != nil {
			t.Fatalf("sequential repair: %v", err)
		}
		repairOracleOut = out
	})
	if repairOracleOut == nil {
		t.Skip("sequential oracle unavailable (database tests off, or the oracle arm already failed)")
	}
	return repairOracleOut
}

// overlapProbe counts concurrently running repair units. With need > 0 the
// first need units to arrive wait for each other (a one-shot barrier), so a
// parallel run is proven to overlap without relying on timing; a run that
// cannot overlap passes the barrier after barrierTimeout and fails the
// assertion instead of hanging. need = 0 never blocks (sequential checks).
type overlapProbe struct {
	need        int
	mu          sync.Mutex
	active, max int
	arrived     int
	open        chan struct{}
}

const barrierTimeout = 30 * time.Second

// hangGuard only stops a broken run from hanging the suite; a correct run
// never reaches it.
const hangGuard = 5 * time.Minute

func (p *overlapProbe) barrier(ctx context.Context) error {
	if p.need <= 0 {
		return nil
	}
	p.mu.Lock()
	if p.open == nil {
		p.open = make(chan struct{})
	}
	open := p.open
	select {
	case <-open: // already passed: never block again
		p.mu.Unlock()
		return nil
	default:
	}
	p.arrived++
	if p.arrived >= p.need {
		close(open)
	}
	p.mu.Unlock()
	select {
	case <-open:
	case <-time.After(barrierTimeout):
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

func (p *overlapProbe) hook(extra func(ctx context.Context, phase string) error) func(context.Context, string, string, string) error {
	return func(ctx context.Context, phase, _, _ string) error {
		p.mu.Lock()
		p.active++
		if p.active > p.max {
			p.max = p.active
		}
		p.mu.Unlock()
		defer func() { p.mu.Lock(); p.active--; p.mu.Unlock() }()
		if err := p.barrier(ctx); err != nil {
			return err
		}
		if extra != nil {
			if err := extra(ctx, phase); err != nil {
				return err
			}
		}
		return nil
	}
}

func (p *overlapProbe) maxActive() int { p.mu.Lock(); defer p.mu.Unlock(); return p.max }

func installRepairHook(h func(context.Context, string, string, string) error) func() {
	repairUnitHook = h
	return func() { repairUnitHook = nil }
}

func TestRepairHistoricalDependenciesParallelMatchesSequential(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	want := repairOracle(t)
	probe := &overlapProbe{need: 2}
	got, err := repairArm(t, 3, func(*DB) func() { return installRepairHook(probe.hook(nil)) }, nil)
	if err != nil {
		t.Fatalf("parallel repair: %v", err)
	}
	if probe.maxActive() < 2 {
		t.Fatalf("lanes never overlapped (max concurrent units %d)", probe.maxActive())
	}
	comparePhaseOutputs(t, "parallel repair", want, got)
}

func TestRepairHistoricalDependenciesLaneErrorCancelsOthersAndRerunMatches(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	want := repairOracle(t)
	boom := errors.New("injected lane failure")
	var mu sync.Mutex
	blocked := 0
	siblingBlocked := make(chan struct{})
	var blockedOnce sync.Once
	probe := &overlapProbe{}
	hook := probe.hook(func(ctx context.Context, phase string) error {
		switch phase {
		case "acute":
			// Fail only once another lane is inside a blocking unit.
			select {
			case <-siblingBlocked:
			case <-time.After(barrierTimeout):
			case <-ctx.Done():
				return ctx.Err()
			}
			return boom
		case "sustained", "passive":
			mu.Lock()
			blocked++
			mu.Unlock()
			blockedOnce.Do(func() { close(siblingBlocked) })
			<-ctx.Done() // only the cancellation by the failing lane frees it
			return ctx.Err()
		}
		return nil
	})
	var rerun map[string][]string
	_, err := repairArm(t, 3, func(*DB) func() { return installRepairHook(hook) }, func(db *DB) {
		// Rerun the whole window on the same data, without the fault.
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		if rerr := db.RepairHistoricalDependencies(ctx, repairAffected, "Europe/Belgrade", repairToday()); rerr != nil {
			t.Errorf("rerun after lane error: %v", rerr)
			return
		}
		rerun = phaseOutputs(t, db)
	})
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "repair acute") {
		t.Fatalf("error = %v, want the acute lane's wrapped failure", err)
	}
	mu.Lock()
	n := blocked
	mu.Unlock()
	if n == 0 {
		t.Fatal("no other lane was inside a blocking unit when acute failed")
	}
	if rerun == nil {
		t.Fatal("rerun did not produce outputs")
	}
	comparePhaseOutputs(t, "rerun after lane error", want, rerun)
}

func TestRepairHistoricalDependenciesTakenPermitRunsSequentially(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	want := repairOracle(t)
	for name, take := range map[string]func(t *testing.T, db *DB) func(){
		"tenant permit": func(t *testing.T, db *DB) func() {
			if !db.tryAcquireParallelRunPermit() {
				t.Fatal("tenant permit already taken")
			}
			return db.releaseParallelRunPermit
		},
		"process permit": func(t *testing.T, _ *DB) func() {
			if !repairParallelProcess.CompareAndSwap(false, true) {
				t.Fatal("process permit already taken")
			}
			return func() { repairParallelProcess.Store(false) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			probe := &overlapProbe{}
			got, err := repairArm(t, 3, func(db *DB) func() {
				release := take(t, db)
				restore := installRepairHook(probe.hook(nil))
				return func() { restore(); release() }
			}, nil)
			if err != nil {
				t.Fatalf("repair with a taken permit must not wait or fail: %v", err)
			}
			if probe.maxActive() != 1 {
				t.Fatalf("units overlapped (%d) although the permit was taken", probe.maxActive())
			}
			comparePhaseOutputs(t, name, want, got)
		})
	}
}

func TestRepairParallelPermits(t *testing.T) {
	saved := envRepairParallelism
	envRepairParallelism = 0 // the default must not depend on the host's HEALTH_REPAIR_PARALLELISM
	defer func() { envRepairParallelism = saved }()
	var db DB
	if db.repairLanes() != DefaultRepairParallelism {
		t.Fatalf("default lanes = %d", db.repairLanes())
	}
	db.SetRepairParallelism(1)
	if db.tryParallelRepair() != nil {
		t.Fatal("parallelism 1 must stay sequential")
	}
	db.SetRepairParallelism(3)
	release := db.tryParallelRepair()
	if release == nil {
		t.Fatal("expected a parallel permit")
	}
	var other DB
	other.SetRepairParallelism(3)
	if other.tryParallelRepair() != nil {
		t.Fatal("a second tenant must not run in parallel at the same time")
	}
	if db.tryParallelRepair() != nil {
		t.Fatal("the same tenant must not take its permit twice")
	}
	release()
	r := other.tryParallelRepair()
	if r == nil {
		t.Fatal("permits not released")
	}
	r()
}

func TestRepairHistoricalDependenciesHonoursParallelismBound(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	want := repairOracle(t)
	probe := &overlapProbe{need: 2}
	got, err := repairArm(t, 2, func(*DB) func() { return installRepairHook(probe.hook(nil)) }, nil)
	if err != nil {
		t.Fatalf("parallel repair: %v", err)
	}
	if m := probe.maxActive(); m != 2 {
		t.Fatalf("max concurrent units = %d, want exactly the bound 2", m)
	}
	comparePhaseOutputs(t, "parallelism 2", want, got)
}

func TestRepairHistoricalDependenciesReturnsFirstLaneError(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	boom := errors.New("injected acute failure")
	later := errors.New("passive failure after acute")
	probe := &overlapProbe{}
	passiveIn := make(chan struct{})
	acuteFailed := make(chan struct{})
	var passiveOnce, acuteOnce sync.Once
	hook := probe.hook(func(ctx context.Context, phase string) error {
		switch phase {
		case "acute":
			// Fail while passive is inside its unit.
			select {
			case <-passiveIn:
			case <-time.After(hangGuard):
			}
			acuteOnce.Do(func() { close(acuteFailed) })
			return boom
		case "recovery":
			// A sibling of acute that finishes late, as a slow rollback would:
			// it returns only after acute has failed, ignoring cancellation.
			select {
			case <-acuteFailed:
			case <-time.After(hangGuard):
			}
		case "passive":
			passiveOnce.Do(func() { close(passiveIn) })
			// Return a different error only after the run was cancelled: the
			// recorder must keep acute's error, which came first.
			select {
			case <-ctx.Done():
			case <-time.After(hangGuard):
			}
			return later
		}
		return nil
	})
	// Four slots: recovery, acute and passive each hold one while they wait
	// for each other, and lane A keeps the fourth.
	_, err := repairArm(t, 4, func(*DB) func() { return installRepairHook(hook) }, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want the first (acute) failure", err)
	}
}
