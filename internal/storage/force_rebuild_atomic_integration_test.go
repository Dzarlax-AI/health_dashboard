package storage

import (
	"errors"
	"strings"
	"testing"
)

func seedForceRebuildFixture(t *testing.T, db *DB) {
	t.Helper()
	id := insertTestRawRecord(t, db, "synthetic-force-rebuild")
	if err := db.InsertPoints(id, []MetricPoint{
		{MetricName: "heart_rate", Date: "2026-01-15 08:00:00 +0000", Source: "Apple Watch", Units: "bpm", Qty: 61},
		{MetricName: "heart_rate_variability", Date: "2026-01-15 08:00:00 +0000", Source: "Apple Watch", Units: "ms", Qty: 55},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.BackfillAggregates(true); err != nil {
		t.Fatal(err)
	}
}

func hourlyRowCount(t *testing.T, db *DB) int {
	t.Helper()
	var n int
	if err := db.pool.QueryRow(t.Context(), `select count(*) from hourly_metrics where metric_name <> 'step_count'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A reader running while the force rebuild is between clear and commit must
// see the previous generation, never empty tables.
func TestForceRebuildReaderSeesOldDataUntilCommit(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedForceRebuildFixture(t, db)
	before := hourlyRowCount(t, db)
	if before == 0 {
		t.Fatal("fixture produced no hourly rows")
	}
	var during int
	forceRebuildAfterClearHook = func() error {
		during = hourlyRowCount(t, db) // separate pool connection
		return nil
	}
	defer func() { forceRebuildAfterClearHook = nil }()
	if err := db.BackfillAggregates(true); err != nil {
		t.Fatal(err)
	}
	if during != before {
		t.Fatalf("reader saw %d hourly rows during rebuild, want the old %d", during, before)
	}
	if after := hourlyRowCount(t, db); after != before {
		t.Fatalf("rebuild changed row count %d -> %d", before, after)
	}
}

// A failure after the clear must roll the clear back and not publish a snapshot.
func TestForceRebuildFailureRollsBackAndSkipsSnapshot(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedForceRebuildFixture(t, db)
	before := hourlyRowCount(t, db)
	boom := errors.New("injected rebuild failure")
	forceRebuildAfterClearHook = func() error { return boom }
	defer func() { forceRebuildAfterClearHook = nil }()
	if err := db.BackfillAggregates(true); !errors.Is(err, boom) {
		t.Fatalf("want injected error, got %v", err)
	}
	if after := hourlyRowCount(t, db); after != before {
		t.Fatalf("failed rebuild left %d hourly rows, want %d", after, before)
	}
}

// Column errors reach the caller instead of being logged and swallowed.
func TestBuildDailyMetricsReturnsColumnError(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedForceRebuildFixture(t, db)
	saved := dailyMetricSpecs
	dailyMetricSpecs = append(append([]aggregationMetricSpec{}, saved...),
		aggregationMetricSpec{column: "no_such_column", metric: "heart_rate"})
	defer func() { dailyMetricSpecs = saved }()
	err := db.BuildDailyMetrics(true)
	if err == nil || !strings.Contains(err.Error(), "no_such_column") {
		t.Fatalf("column error was not returned: %v", err)
	}
	if err := db.BackfillAggregates(true); err == nil {
		t.Fatal("BackfillAggregates published despite a column error")
	}
}

// The force rebuild must hold the maintenance journal before it clears any
// aggregate rows, matching historical maintenance's lock order (journal, then
// hourly rows); the inverse order can deadlock with a concurrent backfill.
func TestForceRebuildLocksMaintenanceJournalBeforeClear(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedForceRebuildFixture(t, db)
	var probeErr error
	forceRebuildAfterClearHook = func() error {
		tx, err := db.pool.Begin(t.Context()) // separate pool connection
		if err != nil {
			return err
		}
		defer tx.Rollback(t.Context())
		var v string
		probeErr = tx.QueryRow(t.Context(), `SELECT value FROM settings WHERE key = $1 FOR UPDATE NOWAIT`, cacheMaintenanceSettingKey).Scan(&v)
		return nil
	}
	defer func() { forceRebuildAfterClearHook = nil }()
	if err := db.BackfillAggregates(true); err != nil {
		t.Fatal(err)
	}
	if probeErr == nil || !strings.Contains(probeErr.Error(), "55P03") {
		t.Fatalf("maintenance journal was not locked after the clear: %v", probeErr)
	}
}
