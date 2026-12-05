package storage

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestCacheMaintenanceResumeNarrowsClampedRangeToFirstValidDate(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var receipt int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO health_records (content_type, payload) VALUES ('application/json', '{}') RETURNING id`).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	for _, date := range []string{"1970-01-01 00:00:00 +0000", "2015-01-05 08:00:00 +0000"} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source)
			VALUES ($1, 'active_energy', 'kcal', $2, 1, 'Watch')`, receipt, date); err != nil {
			t.Fatal(err)
		}
	}
	// Interrupted mid-baseline, before the guard, with a 1970 range start.
	if _, err := db.withCacheMaintenanceTx(ctx, func(_ pgx.Tx, state *CacheMaintenanceState) error {
		state.TargetIdentity = CacheMaintenanceIdentity()
		state.Phase = CacheMaintenancePhaseBaseline
		state.FromDate = "1970-01-01"
		state.NextDate = "1970-01-05"
		state.EndDate = "2015-01-08"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.FromDate != EarliestPlausibleHealthDate {
		t.Fatalf("load did not clamp: %#v", loaded)
	}
	narrowed, err := db.narrowClampedMaintenanceRange(ctx, loaded)
	if err != nil {
		t.Fatal(err)
	}
	if narrowed.FromDate != "2015-01-05" || narrowed.NextDate != "2015-01-05" || narrowed.Phase != CacheMaintenancePhaseBaseline {
		t.Fatalf("narrowed state = %#v", narrowed)
	}

	// A cursor already past the first valid date is preserved.
	if _, err := db.withCacheMaintenanceTx(ctx, func(_ pgx.Tx, state *CacheMaintenanceState) error {
		state.FromDate = EarliestPlausibleHealthDate
		state.NextDate = "2015-01-07"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	loaded, _ = db.LoadCacheMaintenance(ctx)
	narrowed, err = db.narrowClampedMaintenanceRange(ctx, loaded)
	if err != nil {
		t.Fatal(err)
	}
	if narrowed.FromDate != "2015-01-05" || narrowed.NextDate != "2015-01-07" {
		t.Fatalf("cursor past the first date not preserved: %#v", narrowed)
	}

	// Walking from 2000 to 2015 in every phase would not finish in the deadline.
	if err := db.RunCacheMaintenance(ctx, "UTC", func([]string) error { return nil }); err != nil {
		t.Fatalf("run: %v", err)
	}
	state, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.TargetIdentity != "" || state.CompletedIdentity != CacheMaintenanceIdentity() {
		t.Fatalf("run did not complete: %#v", state)
	}
}
