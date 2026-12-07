package storage

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
// was still durably dirty when the maintenance finish woke the dependent stages
// (those are the dates the coordinator would capture).
func runDirtyAbsorption(t *testing.T, today string, applied, remarked, pending, outside []string) map[string]int {
	t.Helper()
	return runDirtyAbsorptionFailing(t, today, false, applied, remarked, pending, outside)
}

// localNoon is an instant at noon UTC of the date, which is the same calendar
// date in Europe/Belgrade.
func localNoon(date string) time.Time {
	d, err := time.Parse(isoDate, date)
	if err != nil {
		panic(err)
	}
	return d.Add(12 * time.Hour)
}

// runDirtyAbsorptionFailing optionally makes the first absorption fail with a
// transient error; the run is then repeated, as the startup requeue does.
func runDirtyAbsorptionFailing(t *testing.T, today string, failFirstAbsorb bool, applied, remarked, pending, outside []string) map[string]int {
	t.Helper()
	var now time.Time
	if today != "" {
		now = localNoon(today)
	}
	return runDirtyAbsorptionAt(t, now, "2024-01-31", failFirstAbsorb, applied, remarked, pending, outside)
}

// runDirtyAbsorptionAt runs the recompute over 2024-01-01..to with the runner's
// clock fixed at now (zero: the real clock).
func runDirtyAbsorptionAt(t *testing.T, now time.Time, to string, failFirstAbsorb bool, applied, remarked, pending, outside []string, opts ...MaintenanceOption) map[string]int {
	t.Helper()
	const from = "2024-01-01"
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	if !now.IsZero() {
		maintenanceNow = func() time.Time { return now }
		t.Cleanup(func() { maintenanceNow = time.Now })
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
	seen := map[string]int{}
	finish := func(dates []string) error {
		if len(dates) != 0 {
			t.Errorf("the maintenance finish must only wake the stages, got dates %v", dates)
		}
		captured, err := db.CaptureCacheDirty(ctx, nil) // what the coordinator captures
		if err != nil {
			return err
		}
		for d := range captured {
			seen[d]++
		}
		return db.CompleteCacheDirty(ctx, captured) // the coordinator's completion
	}
	if failFirstAbsorb {
		fired := false
		maintenanceAbsorbHook = func() error {
			if fired {
				return nil
			}
			fired = true
			return errors.New("injected transient absorption failure")
		}
		t.Cleanup(func() { maintenanceAbsorbHook = nil })
		if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", finish, opts...); err == nil || !fired {
			t.Fatalf("expected the injected absorption failure, got %v (fired=%v)", err, fired)
		}
		state, err := db.LoadCacheMaintenance(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// The transition did not commit: the cursor stays at the start of the
		// last aggregate unit (earlier units stay checkpointed) and the retry
		// replays that unit and repeats absorption.
		span, _ := maintenancePhaseSpan(CacheMaintenancePhaseAggregates)
		lastUnit := from
		for addDays(lastUnit, span) <= to {
			lastUnit = addDays(lastUnit, span)
		}
		if lastUnit == from {
			t.Fatalf("fixture %s..%s fits one aggregate unit of %d dates; it must span more", from, to, span)
		}
		if state.Phase != CacheMaintenancePhaseAggregates || state.NextDate != lastUnit {
			t.Fatalf("after the failed absorption the cursor is %s %s, want aggregates %s", state.Phase, state.NextDate, lastUnit)
		}
		if len(seen) != 0 {
			t.Fatalf("finish ran before absorption succeeded: %v", seen)
		}
	}
	if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", finish, opts...); err != nil {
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
// dates outside the range stay durable for the dependent stages, each once.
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
		t.Fatalf("durable dirty dates at finish = %v, want %v (absorbed: %v)", seen, want, applied)
	}
}

// A transient failure of the absorption step rolls back the aggregate-to-baseline
// transition with it, so the retry repeats absorption and ends with the same set
// of dates as a clean run.
func TestAbsorptionFailureIsRetriedWithThePhaseTransition(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-week fixture")
	}
	applied := []string{"2024-01-20", "2024-01-21"}
	earlyWindow := []string{"2024-01-10"}
	remarked := []string{"2024-01-25"}
	pending := []string{"2024-01-22"}
	outside := []string{"2023-06-01", "2025-03-01"}
	// The run spans more than one aggregate unit, so the failure happens after
	// an earlier unit was checkpointed and the retry replays only the last one.
	const to = "2024-02-15"
	seen := runDirtyAbsorptionAt(t, localNoon(to), to, true, append(append([]string{}, applied...), earlyWindow...), remarked, pending, outside)
	if want := wantOnce(earlyWindow, remarked, pending, outside); !reflect.DeepEqual(seen, want) {
		t.Fatalf("durable dirty dates at finish = %v, want the clean-run set %v", seen, want)
	}
}

// The tenant-local date comes from the runner's location. At 00:30 in Belgrade
// UTC is still the previous day: a run that ends on the UTC date does not reach
// the local today, so nothing may be absorbed.
func TestAbsorptionJudgesTodayInTheRunnersLocation(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-week fixture")
	}
	now := time.Date(2024, 1, 30, 23, 30, 0, 0, time.UTC) // 2024-01-31 00:30 in Europe/Belgrade
	applied := []string{"2024-01-20", "2024-01-21"}
	pending := []string{"2024-01-22"}
	seen := runDirtyAbsorptionAt(t, now, "2024-01-30", false, applied, nil, pending, nil)
	if want := wantOnce(applied, pending); !reflect.DeepEqual(seen, want) {
		t.Fatalf("durable dirty dates at finish = %v, want %v: the run ends on the UTC date, before the local today", seen, want)
	}
	// Control: when the run reaches the local date the same entries are absorbed.
	seen = runDirtyAbsorptionAt(t, now, "2024-01-31", false, applied, nil, pending, nil)
	if want := wantOnce(pending); !reflect.DeepEqual(seen, want) {
		t.Fatalf("control run: durable dirty dates at finish = %v, want %v", seen, want)
	}
}

// If the tenant timezone changes during the aggregate phase, or cannot be read at
// the transition, absorption is skipped entirely: every applied date stays
// durable and reaches finish, and the phase transition still commits.
func TestAbsorptionSkippedWhenZoneChangedOrUnreadable(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-week fixture")
	}
	applied := []string{"2024-01-20", "2024-01-21"}
	pending := []string{"2024-01-22"}
	for _, tc := range []struct {
		name string
		read func(context.Context, pgx.Tx) (string, error)
	}{
		{"zone changed", func(context.Context, pgx.Tx) (string, error) { return "America/New_York", nil }},
		{"read error", func(context.Context, pgx.Tx) (string, error) { return "", errors.New("injected settings read failure") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := maintenanceZoneRead
			t.Cleanup(func() { maintenanceZoneRead = orig })
			maintenanceZoneRead = tc.read
			seen := runDirtyAbsorption(t, "2024-01-31", applied, nil, pending, nil)
			if want := wantOnce(applied, pending); !reflect.DeepEqual(seen, want) {
				t.Fatalf("durable dirty dates at finish = %v, want %v (nothing absorbed)", seen, want)
			}
		})
	}
}

// With the tenant timezone unset the caller disables absorption: no dirty
// generation is deleted at the transition, even one a foreground refresh applied
// at exactly its generation, and the run still completes every phase.
func TestRunCacheMaintenanceWithoutAbsorptionKeepsEveryGeneration(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-week fixture")
	}
	applied := []string{"2024-01-20", "2024-01-21"}
	pending := []string{"2024-01-22"}
	seen := runDirtyAbsorptionAt(t, localNoon("2024-01-31"), "2024-01-31", false, applied, nil, pending, nil, WithoutAbsorption())
	if want := wantOnce(applied, pending); !reflect.DeepEqual(seen, want) {
		t.Fatalf("durable dirty dates at finish = %v, want %v (nothing absorbed)", seen, want)
	}
}

// The shared fixture DB must not carry foreground-applied generations from one
// test into the next: the tables are truncated, the in-memory map is not.
func TestFixtureResetClearsAppliedGenerations(t *testing.T) {
	db, cleanup := testDB(t)
	db.cacheMu.Lock()
	db.cacheAppliedGenerations = map[string]uint64{"2024-01-20": 9}
	db.cacheMu.Unlock()
	cleanup()
	db, cleanup = testDB(t)
	defer cleanup()
	db.cacheMu.Lock()
	defer db.cacheMu.Unlock()
	if n := len(db.cacheAppliedGenerations); n != 0 {
		t.Fatalf("applied generations survived the fixture reset: %v", db.cacheAppliedGenerations)
	}
}

// A run that ends before the tenant-local today does not cover the repair window
// of any correction (date-17 through today): nothing is absorbed and every
// applied date stays durable for its downstream repair.
func TestFullRecomputeEndingBeforeTodayAbsorbsNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-week fixture")
	}
	applied := []string{"2024-01-20", "2024-01-21"}
	pending := []string{"2024-01-22"}
	seen := runDirtyAbsorption(t, "", applied, nil, pending, nil) // real today is long after the range
	if want := wantOnce(applied, pending); !reflect.DeepEqual(seen, want) {
		t.Fatalf("durable dirty dates at finish = %v, want %v", seen, want)
	}
}

// coordinatorHarness drives the real coordinator with counting callbacks. The
// first rebuild blocks until release is closed.
type coordinatorHarness struct {
	t           *testing.T
	ctx         context.Context
	db          *DB
	coordinator *TodayDerivedStateCoordinator
	entered     chan struct{}
	release     chan struct{}
	timeout     time.Duration

	mu      sync.Mutex
	rebuilt map[string]int
	derived map[string]int // derive is RepairHistoricalDependencies in production
	once    sync.Once
}

func newCoordinatorHarness(t *testing.T, ctx context.Context, db *DB) *coordinatorHarness {
	h := &coordinatorHarness{t: t, ctx: ctx, db: db, entered: make(chan struct{}, 1), release: make(chan struct{}),
		timeout: 150 * time.Millisecond, rebuilt: map[string]int{}, derived: map[string]int{}}
	h.coordinator = NewTodayDerivedStateCoordinator(nil)
	h.coordinator.refreshEnergy = func(context.Context, *DB, string, string) bool { return true }
	h.coordinator.repeatDelay = 10 * time.Millisecond
	return h
}

func (h *coordinatorHarness) rebuild(dates []string) error {
	h.once.Do(func() { h.entered <- struct{}{} })
	<-h.release
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, d := range dates {
		h.rebuilt[d]++
	}
	return nil
}

func (h *coordinatorHarness) derive(dates []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, d := range dates {
		h.derived[d]++
	}
	return nil
}

func (h *coordinatorHarness) trigger(dates []string, cacheReady bool) {
	h.coordinator.TriggerRefresh(h.ctx, h.db, "test", TodayDerivedRefresh{Dates: dates, CacheReady: cacheReady},
		h.rebuild, h.derive, func() string { return "UTC" }, nil)
}

// finish is the production callback shape: wake the coordinator, then wait for
// idle with a bounded budget.
func (h *coordinatorHarness) finish(dates []string) error {
	h.trigger(dates, len(dates) == 0)
	waitCtx, stop := context.WithTimeout(h.ctx, h.timeout)
	defer stop()
	return h.coordinator.WaitForIdle(waitCtx, h.db)
}

func (h *coordinatorHarness) waitEntered() {
	h.t.Helper()
	select {
	case <-h.entered:
	case <-time.After(30 * time.Second):
		h.t.Fatal("the coordinator pass never started")
	}
}

func (h *coordinatorHarness) assertOnce(dates []string) {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, d := range dates {
		if h.rebuilt[d] != 1 || h.derived[d] != 1 {
			h.t.Errorf("%s: rebuilt %d, repaired %d times, want once each", d, h.rebuilt[d], h.derived[d])
		}
	}
}

func seedDirtyHarness(t *testing.T, dirty []string) (*DB, func(), context.Context, context.CancelFunc, *coordinatorHarness) {
	t.Helper()
	const from, to = "2024-01-01", "2024-01-14"
	db, cleanup := testDB(t)
	seedPhaseChunkFixture(t, db, from, to)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	if err := db.MarkCacheDirty(ctx, dirty); err != nil {
		t.Fatal(err)
	}
	return db, cleanup, ctx, cancel, newCoordinatorHarness(t, ctx, db)
}

// A requeue after a WaitForIdle timeout only wakes the coordinator again: the
// dirty dates, captured once from the journal, are rebuilt and repaired once.
func TestWaitForIdleTimeoutDoesNotRependInFlightDates(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-week fixture")
	}
	dirty := []string{"2024-01-05", "2024-01-06", "2024-01-07", "2024-01-08"}
	db, cleanup, ctx, cancel, h := seedDirtyHarness(t, dirty)
	defer cleanup()
	defer cancel()
	// The first run times out waiting on the blocked pass; its requeue runs while
	// that pass is still in flight and times out again.
	for i := 0; i < 2; i++ {
		if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", h.finish); err == nil {
			t.Fatalf("run %d: expected a WaitForIdle timeout", i+1)
		}
	}
	close(h.release)
	h.timeout = 30 * time.Second
	if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", h.finish); err != nil {
		t.Fatalf("final run: %v", err)
	}
	h.assertOnce(dirty)
	if left := dirtyDates(t, db); len(left) != 0 {
		t.Fatalf("dirty dates left: %v", left)
	}
}

// An ingest-triggered coordinator pass that has captured a generation and is
// still deriving owns it. Maintenance, which has read the same dirty set, then
// finishes: each date is rebuilt once and repaired once.
func TestMaintenanceFinishAfterIngestPassCapturedSameGeneration(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-week fixture")
	}
	dirty := []string{"2024-01-05", "2024-01-06"}
	db, cleanup, ctx, cancel, h := seedDirtyHarness(t, dirty)
	defer cleanup()
	defer cancel()
	finish := func(dates []string) error {
		// Ordering: maintenance has read the dirty dates; only now does the ingest
		// pass capture the same generation, before the maintenance finish runs.
		h.trigger(dirty, false)
		h.waitEntered()
		return h.finish(dates)
	}
	if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", finish); err == nil {
		t.Fatal("expected a WaitForIdle timeout while the ingest pass is in flight")
	}
	close(h.release)
	h.timeout = 30 * time.Second
	if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", h.finish); err != nil {
		t.Fatalf("final run: %v", err)
	}
	h.assertOnce(dirty)
}

// A date read at generation 1 and dirtied again before the coordinator captures
// the journal is processed once, at generation 2; generation 1 is never
// re-pended.
func TestMaintenanceFinishProcessesNewerGenerationOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-week fixture")
	}
	dirty := []string{"2024-01-05", "2024-01-06"}
	db, cleanup, ctx, cancel, h := seedDirtyHarness(t, dirty) // generation 1
	defer cleanup()
	defer cancel()
	close(h.release) // no blocked pass in this scenario
	h.timeout = 30 * time.Second
	finish := func(dates []string) error {
		if err := db.MarkCacheDirty(ctx, dirty[:1]); err != nil { // generation 2 for one date
			return err
		}
		return h.finish(dates)
	}
	if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", finish); err != nil {
		t.Fatalf("run: %v", err)
	}
	h.assertOnce(dirty)
	if left := dirtyDates(t, db); len(left) != 0 {
		t.Fatalf("dirty dates left: %v", left)
	}
}
