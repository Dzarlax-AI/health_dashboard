package storage

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestCacheMaintenanceClampsSavedEpochCursorAndRuns(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// A journal written before the guard: interrupted mid-baseline with a 1970
	// range start.
	if _, err := db.withCacheMaintenanceTx(ctx, func(_ pgx.Tx, state *CacheMaintenanceState) error {
		state.TargetIdentity = CacheMaintenanceIdentity()
		state.Phase = CacheMaintenancePhaseBaseline
		state.FromDate = "1970-01-01"
		state.NextDate = "1970-01-05"
		state.EndDate = "2000-01-04"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	state, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != CacheMaintenancePhaseBaseline || state.FromDate != EarliestPlausibleHealthDate || state.NextDate != EarliestPlausibleHealthDate {
		t.Fatalf("saved cursor not clamped, phase kept: %#v", state)
	}
	if err := db.RunCacheMaintenance(ctx, "UTC", func([]string) error { return nil }); err != nil {
		t.Fatalf("run: %v", err)
	}
	state, err = db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.TargetIdentity != "" || state.CompletedIdentity != CacheMaintenanceIdentity() {
		t.Fatalf("run did not complete: %#v", state)
	}
	var before int
	if err := db.pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM daily_scores WHERE date < '2000') + (SELECT COUNT(*) FROM hourly_metrics WHERE hour < '2000')`).Scan(&before); err != nil || before != 0 {
		t.Fatalf("rows before 2000: %d err=%v", before, err)
	}
}

func TestCacheMaintenanceSettlesEpochDirtyAndKeepsValid(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	valid := db.Today()

	// A pre-guard journal: one epoch obligation next to a real one.
	if _, err := db.withCacheMaintenanceTx(ctx, func(_ pgx.Tx, state *CacheMaintenanceState) error {
		state.Generation++
		state.Dirty["1970-01-01"] = state.Generation
		state.Generation++
		state.Dirty[valid] = state.Generation
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	captured, err := db.CaptureCacheDirty(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(captured) != 1 || captured[valid] == 0 {
		t.Fatalf("captured %v, want only %s", captured, valid)
	}
	if st, err := db.LoadCacheMaintenance(ctx); err != nil || len(st.Dirty) != 1 || st.Dirty[valid] == 0 {
		t.Fatalf("durable dirty %v err=%v", st.Dirty, err)
	}

	// New epoch obligations are never recorded.
	if err := db.MarkCacheDirty(ctx, []string{"1970-01-01"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := db.LoadCacheMaintenance(ctx); len(st.Dirty) != 1 {
		t.Fatalf("epoch dirty recorded: %v", st.Dirty)
	}

	// The repair window is derived only from valid dates.
	now := time.Now().UTC()
	fromMixed, _, _ := readinessRedesignRoutineWindow([]string{"1970-01-01", valid}, now)
	fromValid, _, _ := readinessRedesignRoutineWindow([]string{valid}, now)
	if fromMixed != fromValid || fromMixed < EarliestPlausibleHealthDate {
		t.Fatalf("mixed window from %s, valid-only %s", fromMixed, fromValid)
	}
	if _, _, ok := readinessRedesignRoutineWindow([]string{"1970-01-01"}, now); ok {
		t.Fatal("epoch-only dates opened a repair window")
	}
	if err := db.RepairHistoricalDependencies(ctx, []string{"1970-01-01"}, "UTC", now); err != nil {
		t.Fatal(err)
	}
}
