package storage

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"
)

func dirtyDates(t *testing.T, db *DB) map[string]uint64 {
	t.Helper()
	state, err := db.LoadCacheMaintenance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return state.Dirty
}

// runDirtyAbsorption seeds the dirty sets, runs a full recompute over
// 2024-01-01..2024-01-31 with the given "today", and returns how often each date
// reached the dependent stages.
func runDirtyAbsorption(t *testing.T, today string, applied, remarked, pending, outside []string) map[string]int {
	t.Helper()
	const from, to = "2024-01-01", "2024-01-31"
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	if today != "" {
		maintenanceToday = func(*DB) string { return today }
		t.Cleanup(func() { maintenanceToday = func(s *DB) string { return s.Today() } })
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if _, err := db.BeginCacheMaintenance(ctx, from, to); err != nil {
		t.Fatal(err)
	}
	for _, set := range [][]string{applied, remarked} {
		if len(set) == 0 {
			continue
		}
		if err := db.MarkCacheDirty(ctx, set); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertRecentCache(set, false); err != nil { // the foreground refresh
			t.Fatal(err)
		}
	}
	if len(remarked) != 0 {
		if err := db.MarkCacheDirty(ctx, remarked); err != nil { // mutated after its refresh
			t.Fatal(err)
		}
	}
	for _, set := range [][]string{pending, outside} {
		if len(set) == 0 {
			continue
		}
		if err := db.MarkCacheDirty(ctx, set); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	seen := map[string]int{}
	finish := func(dates []string) error {
		mu.Lock()
		for _, d := range dates {
			seen[d]++
		}
		mu.Unlock()
		if len(dates) == 0 {
			return nil
		}
		captured, err := db.CaptureCacheDirty(ctx, dates)
		if err != nil {
			return err
		}
		return db.CompleteCacheDirty(ctx, captured) // the coordinator's completion
	}
	if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", finish); err != nil {
		t.Fatalf("RunCacheMaintenance: %v", err)
	}
	if left := dirtyDates(t, db); len(left) != 0 {
		t.Fatalf("dirty dates left after completion: %v", left)
	}
	return seen
}

func wantOnce(sets ...[]string) map[string]int {
	want := map[string]int{}
	for _, set := range sets {
		for _, d := range set {
			want[d] = 1
		}
	}
	return want
}

// A full recompute absorbs a dirty date that a foreground refresh already
// applied at the current generation, when the run covers the date's whole repair
// window (date-17 >= from, end >= today). Dates dirtied again after that
// refresh, dates nothing applied, dates whose window starts before the run and
// dates outside the range still reach the dependent stages, each exactly once.
func TestFullRecomputeAbsorbsAppliedDirtyDatesOnly(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-week fixture")
	}
	applied := []string{"2024-01-20", "2024-01-21"} // window 01-03..today lies inside the run
	earlyWindow := []string{"2024-01-10"}           // applied, but date-17 is before the run's start
	remarked := []string{"2024-01-25"}              // applied, then mutated again
	pending := []string{"2024-01-22"}               // marked, never applied (for example before a restart)
	outside := []string{"2023-06-01", "2025-03-01"}
	seen := runDirtyAbsorption(t, "2024-01-31", append(append([]string{}, applied...), earlyWindow...), remarked, pending, outside)
	if want := wantOnce(earlyWindow, remarked, pending, outside); !reflect.DeepEqual(seen, want) {
		t.Fatalf("dates handed to the dependent stages = %v, want %v (absorbed: %v)", seen, want, applied)
	}
}

// A run that ends before the tenant-local today does not cover the repair window
// of any correction (date-17 through today): nothing is absorbed and every
// applied date still gets its downstream repair.
func TestFullRecomputeEndingBeforeTodayAbsorbsNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-week fixture")
	}
	applied := []string{"2024-01-20", "2024-01-21"}
	pending := []string{"2024-01-22"}
	seen := runDirtyAbsorption(t, "", applied, nil, pending, nil) // real today is long after the range
	if want := wantOnce(applied, pending); !reflect.DeepEqual(seen, want) {
		t.Fatalf("dates handed to the dependent stages = %v, want %v", seen, want)
	}
}

// An ingest-triggered coordinator pass that has captured a generation and is
// still deriving owns it: the maintenance finish must not pend the date again.
func TestMaintenanceFinishSkipsGenerationsClaimedByIngestPass(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-week fixture")
	}
	const from, to = "2024-01-01", "2024-01-14"
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	dirty := []string{"2024-01-05", "2024-01-06"}
	if err := db.MarkCacheDirty(ctx, dirty); err != nil { // ingest marks before its writes
		t.Fatal(err)
	}
	coordinator := NewTodayDerivedStateCoordinator(nil)
	coordinator.refreshEnergy = func(context.Context, *DB, string, string) bool { return true }
	coordinator.repeatDelay = 10 * time.Millisecond
	entered, release := make(chan struct{}, 1), make(chan struct{})
	var mu sync.Mutex
	rebuilt, derived := map[string]int{}, map[string]int{}
	var once sync.Once
	rebuild := func(dates []string) error {
		once.Do(func() { entered <- struct{}{} })
		<-release
		mu.Lock()
		for _, d := range dates {
			rebuilt[d]++
		}
		mu.Unlock()
		return nil
	}
	derive := func(dates []string) error {
		mu.Lock()
		for _, d := range dates {
			derived[d]++
		}
		mu.Unlock()
		return nil
	}
	trigger := func(dates []string, ready bool) {
		coordinator.TriggerRefresh(ctx, db, "test", TodayDerivedRefresh{Dates: dates, CacheReady: ready},
			rebuild, derive, func() string { return "UTC" }, nil)
	}
	trigger(dirty, false) // the ingest-triggered pass
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the ingest pass never started")
	}
	timeout := 150 * time.Millisecond
	finish := func(dates []string) error {
		trigger(dates, len(dates) == 0)
		waitCtx, stop := context.WithTimeout(ctx, timeout)
		defer stop()
		return coordinator.WaitForIdle(waitCtx, db)
	}
	if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", finish); err == nil {
		t.Fatal("expected a WaitForIdle timeout while the ingest pass is in flight")
	}
	close(release)
	timeout = 30 * time.Second
	if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", finish); err != nil {
		t.Fatalf("final run: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, d := range dirty {
		if rebuilt[d] != 1 || derived[d] != 1 {
			t.Errorf("%s: rebuilt %d, derived %d times, want once each", d, rebuilt[d], derived[d])
		}
	}
}

// A requeue after a WaitForIdle timeout must not pend the in-flight set again:
// every dirty date is rebuilt and derived exactly once.
func TestWaitForIdleTimeoutDoesNotRependInFlightDates(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-week fixture")
	}
	const from, to = "2024-01-01", "2024-01-14"
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if _, err := db.BeginCacheMaintenance(ctx, from, to); err != nil {
		t.Fatal(err)
	}
	dirty := []string{"2024-01-05", "2024-01-06", "2024-01-07", "2024-01-08"}
	if err := db.MarkCacheDirty(ctx, dirty); err != nil {
		t.Fatal(err)
	}

	coordinator := NewTodayDerivedStateCoordinator(nil)
	coordinator.refreshEnergy = func(context.Context, *DB, string, string) bool { return true }
	coordinator.repeatDelay = 10 * time.Millisecond
	release := make(chan struct{})
	var mu sync.Mutex
	rebuilt, derived := map[string]int{}, map[string]int{}
	rebuild := func(dates []string) error {
		<-release // a slow first pass
		mu.Lock()
		for _, d := range dates {
			rebuilt[d]++
		}
		mu.Unlock()
		return nil
	}
	derive := func(dates []string) error {
		mu.Lock()
		for _, d := range dates {
			derived[d]++
		}
		mu.Unlock()
		return nil
	}
	timeout := 150 * time.Millisecond
	finish := func(dates []string) error {
		coordinator.TriggerRefresh(ctx, db, "test", TodayDerivedRefresh{Dates: dates, CacheReady: len(dates) == 0},
			rebuild, derive, func() string { return "UTC" }, nil)
		waitCtx, stop := context.WithTimeout(ctx, timeout)
		defer stop()
		return coordinator.WaitForIdle(waitCtx, db)
	}

	// The first run times out waiting on the blocked pass; its requeue runs while
	// that pass is still in flight and times out again.
	for i := 0; i < 2; i++ {
		if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", finish); err == nil {
			t.Fatalf("run %d: expected a WaitForIdle timeout", i+1)
		}
	}
	close(release)
	timeout = 30 * time.Second
	if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", finish); err != nil {
		t.Fatalf("final run: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, d := range dirty {
		if rebuilt[d] != 1 || derived[d] != 1 {
			t.Errorf("%s: rebuilt %d, derived %d times, want once each", d, rebuilt[d], derived[d])
		}
	}
	if left := dirtyDates(t, db); len(left) != 0 {
		t.Fatalf("dirty dates left: %v", left)
	}
}

// A date dirtied again after it was handed over is handed over again, once.
func TestUndeliveredDirtyDatesResubmitsNewerGenerations(t *testing.T) {
	db := &DB{}
	first := db.undeliveredDirtyDates(map[string]uint64{"2024-01-01": 1, "2024-01-02": 1})
	if !reflect.DeepEqual(first, []string{"2024-01-01", "2024-01-02"}) {
		t.Fatalf("first submission %v", first)
	}
	if again := db.undeliveredDirtyDates(map[string]uint64{"2024-01-01": 1, "2024-01-02": 1}); len(again) != 0 {
		t.Fatalf("same generations resubmitted: %v", again)
	}
	next := db.undeliveredDirtyDates(map[string]uint64{"2024-01-01": 1, "2024-01-02": 2})
	if !reflect.DeepEqual(next, []string{"2024-01-02"}) {
		t.Fatalf("a newer generation must be submitted again, got %v", next)
	}
	// A completed date leaves the ledger; dirtied later it is new work.
	db.undeliveredDirtyDates(map[string]uint64{"2024-01-01": 1})
	if got := db.undeliveredDirtyDates(map[string]uint64{"2024-01-01": 1, "2024-01-02": 2}); !reflect.DeepEqual(got, []string{"2024-01-02"}) {
		t.Fatalf("a date dirtied again after completion must be submitted, got %v", got)
	}
}
