package storage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func dailySleepTotal(t *testing.T, db *DB, day string) *float64 {
	t.Helper()
	var v *float64
	if err := db.pool.QueryRow(context.Background(), `SELECT sleep_total::float8 FROM daily_scores WHERE date=$1`, day).Scan(&v); err != nil {
		t.Fatalf("sleep_total %s: %v", day, err)
	}
	return v
}

// A pair crossing local midnight whose deleted rendering was the last sleep
// input of its day must not leave that day's retained sleep block behind; a
// day that still has other sleep input keeps its block until the rebuild.
func TestInstantDedupInvalidatesEmptiedSleepDay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	defer exec("update hdbt_state set shadow_enabled=false; truncate hdbt_dirty,hdbt_daily_metrics,hdbt_step_repairs,hdbt_daily_withdrawals")
	exec("update hdbt_state set shadow_enabled=true")
	july := time.Date(2026, 7, 3, 0, 0, 0, 0, time.UTC)
	seedPreV26Rows(t, db,
		// 2021-03-17 has no sleep input besides the deleted +0200 copy.
		dedupSeedRow{"sleep_total", "2021-03-16 23:30:00 +0100", dedupWatch, 0.5, time.Time{}},
		dedupSeedRow{"sleep_total", "2021-03-17 00:30:00 +0200", dedupWatch, 0.5, july},
		// 2021-03-21 keeps another night after its copy is deleted.
		dedupSeedRow{"sleep_total", "2021-03-20 23:30:00 +0100", dedupWatch, 0.5, time.Time{}},
		dedupSeedRow{"sleep_total", "2021-03-21 00:30:00 +0200", dedupWatch, 0.5, july},
		dedupSeedRow{"sleep_total", "2021-03-21 03:00:00 +0100", dedupWatch, 6, time.Time{}},
	)
	days := []string{"2021-03-16", "2021-03-17", "2021-03-20", "2021-03-21"}
	if err := db.UpsertRecentCache(days, false); err != nil {
		t.Fatal(err)
	}
	emptied, kept := dailySleepTotal(t, db, "2021-03-17"), dailySleepTotal(t, db, "2021-03-21")
	if emptied == nil || kept == nil {
		t.Fatalf("seeded sleep blocks missing: 03-17=%v 03-21=%v", emptied, kept)
	}
	keptBefore := *kept

	r := runDedup(t, db, InstantDedupOptions{Apply: true, Metrics: []string{"sleep_total"}})
	if r.RowsDeleted != 2 {
		t.Fatalf("deleted %d", r.RowsDeleted)
	}
	if v := dailySleepTotal(t, db, "2021-03-17"); v != nil {
		t.Fatalf("emptied day keeps sleep_total %v", *v)
	}
	if v := dailySleepTotal(t, db, "2021-03-21"); v == nil || *v != keptBefore {
		t.Fatalf("day with remaining sleep input changed before its rebuild: %v, want %v", v, keptBefore)
	}
	var withdrawn int
	if err := db.pool.QueryRow(ctx, `select count(*) from hdbt_daily_withdrawals where metric_name='sleep_total' and date in ('2021-03-17','2021-03-21')`).Scan(&withdrawn); err != nil || withdrawn != 2 {
		t.Fatalf("dbt sleep withdrawals = %d %v", withdrawn, err)
	}

	// The ordinary dirty-date repair now converges: the retained block is gone.
	captured, err := db.CaptureCacheDirty(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	dirty := make([]string, 0, len(captured))
	for d := range captured {
		dirty = append(dirty, d)
	}
	if err := db.RefreshChangedCache(ctx, dirty); err != nil {
		t.Fatal(err)
	}
	if v := dailySleepTotal(t, db, "2021-03-17"); v != nil {
		t.Fatalf("repaired emptied day sleep_total = %v, want NULL", *v)
	}
	if v := dailySleepTotal(t, db, "2021-03-21"); v == nil || *v != 6 {
		t.Fatalf("repaired 2021-03-21 sleep_total = %v, want 6", v)
	}
	if v := dailySleepTotal(t, db, "2021-03-16"); v == nil || *v != 0.5 {
		t.Fatalf("survivor day sleep_total = %v, want 0.5", v)
	}
}

func TestInstantDedupAndImportLeaseExcludeEachOther(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	seedPreV26Rows(t, db,
		dedupSeedRow{"active_energy", "2021-03-16 19:00:00 +0100", dedupWatch, 1, time.Time{}},
		dedupSeedRow{"active_energy", "2021-03-16 20:00:00 +0200", dedupWatch, 1, time.Time{}},
	)
	apply := InstantDedupOptions{Apply: true, From: "2021-03-01", To: "2021-03-31"}

	// An import holding the key (creating or resolving its lease) makes the
	// dedup run refuse without waiting and without deleting anything.
	holder, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tryImportDedupXactLock(ctx, holder); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DedupInstantRenderings(ctx, apply); err == nil {
		t.Fatal("dedup ran while an import held the exclusion lock")
	}
	_ = holder.Rollback(ctx)
	assertMetricRows(t, db, "active_energy", dedupWatch, 2)

	// An existing lease also makes it refuse.
	session, err := db.BeginAppleHealthXMLImport(ImportOptions{SourceName: "in-flight", SnapshotAt: time.Now(), UnverifiedCoverage: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DedupInstantRenderings(ctx, apply); !errors.Is(err, ErrImportLeaseRunning) {
		t.Fatalf("dedup beside a lease: %v, want ErrImportLeaseRunning", err)
	}
	if _, err := session.Commit(); err != nil {
		t.Fatal(err)
	}

	// While the dedup run holds the key, a new import cannot create its lease.
	var during error
	apply.Progress = func(InstantDedupWindow) {
		_, during = db.BeginAppleHealthXMLImport(ImportOptions{SourceName: "during-dedup", SnapshotAt: time.Now(), UnverifiedCoverage: true})
	}
	r, err := db.DedupInstantRenderings(ctx, apply)
	if err != nil {
		t.Fatal(err)
	}
	if r.RowsDeleted != 1 {
		t.Fatalf("deleted %d", r.RowsDeleted)
	}
	if !errors.Is(during, ErrInstantDedupRunning) {
		t.Fatalf("import during dedup: %v, want ErrInstantDedupRunning", during)
	}
	// The key is released afterwards: imports proceed again.
	commitTestXML(t, db, "after-dedup", []MetricPoint{{MetricName: "active_energy", Units: "kcal", Date: "2021-03-16 20:00:00 +0200", Qty: 1, Source: dedupWatch}}, time.Now())
	assertMetricRows(t, db, "active_energy", dedupWatch, 1)
}

// An import whose lease predates a held key cannot resolve its staged
// renderings while the key is held: resolution fails instead of racing.
func TestImportResolutionRefusedWhileDedupHoldsKey(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	session, err := db.BeginAppleHealthXMLImport(ImportOptions{SourceName: "blocked", SnapshotAt: time.Now(), UnverifiedCoverage: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.AddPoints([]MetricPoint{{MetricName: "active_energy", Units: "kcal", Date: "2021-03-16 20:00:00 +0200", Qty: 1, Source: dedupWatch}}); err != nil {
		t.Fatal(err)
	}
	pool, ok := db.pool.(*pgxpool.Pool)
	if !ok {
		t.Skip("test DB is not a pool")
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+importDedupLockKeySQL+`)`).Scan(&locked); err != nil || !locked {
		t.Fatalf("hold key: %v %v", locked, err)
	}
	if _, err := session.Commit(); !errors.Is(err, ErrInstantDedupRunning) {
		t.Fatalf("commit under held key: %v, want ErrInstantDedupRunning", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock(`+importDedupLockKeySQL+`)`); err != nil {
		t.Fatal(err)
	}
	assertPointMissing(t, db, "active_energy", "2021-03-16 20:00:00 +0200", dedupWatch)
}
