package storage

import (
	"context"
	"math"
	"slices"
	"testing"
	"time"
)

const dedupWatch = "Apple Watch"

type dedupSeedRow struct {
	metric, date, source string
	qty                  float64
	snapshot             time.Time
}

// seedPreV26Rows writes XML archive rows directly, bypassing the v26 resolver,
// exactly as two pre-v26 imports from different DST seasons left them.
func seedPreV26Rows(t *testing.T, db *DB, rows ...dedupSeedRow) int64 {
	t.Helper()
	ctx := context.Background()
	receipt := insertTestRawRecord(t, db, "pre-v26-xml")
	if _, err := db.pool.Exec(ctx, `UPDATE health_records SET content_type='apple-health-import' WHERE id=$1`, receipt); err != nil {
		t.Fatal(err)
	}
	runs := map[time.Time]int64{}
	for _, r := range rows {
		snap := r.snapshot
		if snap.IsZero() {
			snap = time.Date(2026, 3, 23, 0, 0, 0, 0, time.UTC)
		}
		run, ok := runs[snap]
		if !ok {
			if err := db.pool.QueryRow(ctx, `INSERT INTO import_runs (origin, source_name, snapshot_at, status) VALUES ('apple_health_xml','pre-v26',$1,'committed') RETURNING id`, snap).Scan(&run); err != nil {
				t.Fatal(err)
			}
			runs[snap] = run
		}
		var source any = r.source
		if r.source == "" {
			source = nil
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id,metric_name,units,date,qty,source,origin,source_snapshot_at,import_run_id)
			VALUES ($1,$2,CASE WHEN $2='step_count' THEN 'count' ELSE 'kcal' END,$3,$4,$5,'apple_health_xml',$6,$7)`, receipt, r.metric, r.date, r.qty, source, snap, run); err != nil {
			t.Fatalf("seed %+v: %v", r, err)
		}
	}
	return receipt
}

func countPoints(t *testing.T, db *DB) int {
	t.Helper()
	var n int
	if err := db.pool.QueryRow(context.Background(), `SELECT count(*) FROM metric_points`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func dailyCalories(t *testing.T, db *DB, day string) float64 {
	t.Helper()
	var v *float64
	if err := db.pool.QueryRow(context.Background(), `SELECT calories::float8 FROM daily_scores WHERE date=$1`, day).Scan(&v); err != nil {
		t.Fatalf("daily calories %s: %v", day, err)
	}
	if v == nil {
		return math.NaN()
	}
	return *v
}

func runDedup(t *testing.T, db *DB, opts InstantDedupOptions) *InstantDedupReport {
	t.Helper()
	if opts.From == "" {
		opts.From, opts.To = "2021-03-01", "2021-03-31"
	}
	if opts.SampleDays == 0 {
		opts.SampleDays = 5
	}
	if opts.ExampleLimit == 0 {
		opts.ExampleLimit = 10
	}
	r, err := db.DedupInstantRenderings(context.Background(), opts)
	if err != nil {
		t.Fatalf("dedup (apply=%t): %v", opts.Apply, err)
	}
	t.Logf("\n%s", FormatInstantDedupReport(r))
	return r
}

func TestInstantDedupCollapsesDSTRenderingsAndRepairsCaches(t *testing.T) {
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
		// Plain +0100/+0200 pair.
		dedupSeedRow{"active_energy", "2021-03-16 19:06:32 +0100", dedupWatch, 1.25, time.Time{}},
		dedupSeedRow{"active_energy", "2021-03-16 20:06:32 +0200", dedupWatch, 1.25, july},
		// Pair straddling local midnight: the +0200 copy sits on the next day.
		dedupSeedRow{"active_energy", "2021-03-16 23:30:00 +0100", dedupWatch, 0.5, time.Time{}},
		dedupSeedRow{"active_energy", "2021-03-17 00:30:00 +0200", dedupWatch, 0.5, july},
		dedupSeedRow{"active_energy", "2021-03-17 10:00:00 +0100", dedupWatch, 4, time.Time{}},
		// Different quantities at one instant are kept and reported.
		dedupSeedRow{"active_energy", "2021-03-18 10:00:00 +0100", dedupWatch, 2, time.Time{}},
		dedupSeedRow{"active_energy", "2021-03-18 11:00:00 +0200", dedupWatch, 3, july},
		// Same instant and value from different sources is not a duplicate.
		dedupSeedRow{"basal_energy_burned", "2021-03-20 10:00:00 +0100", dedupWatch, 7, time.Time{}},
		dedupSeedRow{"basal_energy_burned", "2021-03-20 11:00:00 +0200", "iPhone", 7, july},
		// A UTC rendering keeps contract 6 read-time aliasing.
		dedupSeedRow{"basal_energy_burned", "2021-03-21 10:00:00 +0100", dedupWatch, 5, time.Time{}},
		dedupSeedRow{"basal_energy_burned", "2021-03-21 09:00:00 +0000", dedupWatch, 5, july},
		// The deleted copy is the only input of its local day.
		dedupSeedRow{"apple_exercise_time", "2021-03-22 23:30:00 +0100", dedupWatch, 3, time.Time{}},
		dedupSeedRow{"apple_exercise_time", "2021-03-23 00:30:00 +0200", dedupWatch, 3, july},
	)
	days := []string{"2021-03-16", "2021-03-17", "2021-03-18", "2021-03-20", "2021-03-21", "2021-03-22", "2021-03-23"}
	if err := db.UpsertRecentCache(days, false); err != nil {
		t.Fatal(err)
	}
	if got := dailyCalories(t, db, "2021-03-16"); math.Abs(got-3) > 1e-4 {
		t.Fatalf("seeded 2021-03-16 calories = %v, want the inflated 3", got)
	}
	var seededHours int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM hourly_metrics WHERE metric_name IN ('active_energy','apple_exercise_time')
		AND hour IN ('2021-03-16 20:00','2021-03-17 00:00','2021-03-23 00:00')`).Scan(&seededHours); err != nil || seededHours != 3 {
		t.Fatalf("seeded duplicate hours = %d %v", seededHours, err)
	}
	before := countPoints(t, db)
	journal, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Dry-run writes nothing: rows, journal generation and dbt queue unchanged.
	dry := runDedup(t, db, InstantDedupOptions{})
	if ex := dry.Metrics["apple_exercise_time"]; ex == nil || ex.RowsDeleted != 1 {
		t.Fatalf("dry-run apple_exercise_time = %+v", ex)
	}
	ae := dry.Metrics["active_energy"]
	if ae == nil || ae.Groups != 2 || ae.RowsDeleted != 2 || math.Abs(ae.QtyDeleted-1.75) > 1e-4 {
		t.Fatalf("dry-run active_energy = %+v", ae)
	}
	if ae.ConflictGroups != 1 || ae.ConflictRows != 2 {
		t.Fatalf("dry-run conflicts = %+v", ae)
	}
	if b := dry.Metrics["basal_energy_burned"]; b != nil && (b.Groups != 0 || b.RowsDeleted != 0) {
		t.Fatalf("cross-source/UTC rows were planned for deletion: %+v", b)
	}
	if len(dry.Examples) != 1 || dry.Examples[0].Action != instantDedupActionConflict {
		t.Fatalf("examples = %+v", dry.Examples)
	}
	if ae.Years["2021"] == nil || ae.Years["2021"].RowsDeleted != 2 {
		t.Fatalf("per-year = %+v", ae.Years)
	}
	if math.Abs(ae.RangeSumBefore-12.5) > 1e-4 || math.Abs(ae.RangeSumAfter-10.75) > 1e-4 {
		t.Fatalf("range sums = %v -> %v", ae.RangeSumBefore, ae.RangeSumAfter)
	}
	if countPoints(t, db) != before {
		t.Fatal("dry-run changed metric_points")
	}
	after, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Generation != journal.Generation || len(after.Dirty) != len(journal.Dirty) {
		t.Fatalf("dry-run changed the journal: %+v -> %+v", journal, after)
	}
	var queued int
	if err := db.pool.QueryRow(ctx, `select count(*) from hdbt_dirty`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("dry-run queued dbt dates: %d %v", queued, err)
	}

	applied := runDedup(t, db, InstantDedupOptions{Apply: true, BackupTable: "metric_points_instant_dedup_backup"})
	if applied.RowsDeleted != 3 || countPoints(t, db) != before-3 {
		t.Fatalf("apply deleted %d rows", applied.RowsDeleted)
	}
	assertPointState(t, db, "active_energy", "2021-03-16 19:06:32 +0100", dedupWatch, 1.25, appleHealthXMLOrigin)
	assertPointState(t, db, "active_energy", "2021-03-16 23:30:00 +0100", dedupWatch, 0.5, appleHealthXMLOrigin)
	assertPointMissing(t, db, "active_energy", "2021-03-16 20:06:32 +0200", dedupWatch)
	assertPointMissing(t, db, "active_energy", "2021-03-17 00:30:00 +0200", dedupWatch)
	assertPointState(t, db, "active_energy", "2021-03-18 11:00:00 +0200", dedupWatch, 3, appleHealthXMLOrigin)
	assertPointState(t, db, "basal_energy_burned", "2021-03-20 11:00:00 +0200", "iPhone", 7, appleHealthXMLOrigin)
	assertPointState(t, db, "basal_energy_burned", "2021-03-21 09:00:00 +0000", dedupWatch, 5, appleHealthXMLOrigin)

	// The survivor inherits the fresher copy's snapshot, as a v26 promotion
	// of the newer export would have refreshed the stored row.
	var snap time.Time
	if err := db.pool.QueryRow(ctx, `SELECT source_snapshot_at FROM metric_points WHERE metric_name='active_energy' AND date='2021-03-16 19:06:32 +0100'`).Scan(&snap); err != nil {
		t.Fatal(err)
	}
	if !snap.Equal(july) || applied.SurvivorsRefreshed != 3 {
		t.Fatalf("survivor snapshot = %v refreshed=%d", snap, applied.SurvivorsRefreshed)
	}
	var deletedBackups, survivorBackups int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE dedup_role='deleted'), count(*) FILTER (WHERE dedup_role='survivor_before')
		FROM metric_points_instant_dedup_backup`).Scan(&deletedBackups, &survivorBackups); err != nil {
		t.Fatal(err)
	}
	if deletedBackups != 3 || survivorBackups != 3 {
		t.Fatalf("backup rows deleted=%d survivor=%d", deletedBackups, survivorBackups)
	}

	// Both local days of the midnight-straddling pair are dirty, in the Go
	// journal and in the dbt worker queue, with aggregate withdrawals.
	state, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, day := range []string{"2021-03-16", "2021-03-17"} {
		if state.Dirty[day] == 0 {
			t.Fatalf("journal dirty = %v, missing %s", state.Dirty, day)
		}
		var n int
		if err := db.pool.QueryRow(ctx, `select count(*) from hdbt_dirty where date=$1`, day).Scan(&n); err != nil || n != 1 {
			t.Fatalf("hdbt_dirty %s = %d %v", day, n, err)
		}
	}
	if state.Dirty["2021-03-18"] != 0 || state.Dirty["2021-03-20"] != 0 {
		t.Fatalf("untouched days marked dirty: %v", state.Dirty)
	}
	var withdrawn []string
	if err := db.pool.QueryRow(ctx, `select coalesce(array_agg(date order by date),'{}') from hdbt_daily_withdrawals where metric_name='active_energy'`).Scan(&withdrawn); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(withdrawn, []string{"2021-03-16", "2021-03-17"}) {
		t.Fatalf("withdrawals = %v", withdrawn)
	}

	// Idempotent: a second run finds nothing.
	again := runDedup(t, db, InstantDedupOptions{Apply: true})
	if again.RowsDeleted != 0 || again.WindowsApplied != 0 {
		t.Fatalf("second apply deleted %d rows in %d windows", again.RowsDeleted, again.WindowsApplied)
	}

	// The existing repair path (the coordinator's RefreshChangedCache over
	// captured dirty dates) yields the de-duplicated daily totals.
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
	if got := dailyCalories(t, db, "2021-03-16"); math.Abs(got-1.75) > 1e-4 {
		t.Fatalf("repaired 2021-03-16 calories = %v, want 1.75", got)
	}
	if got := dailyCalories(t, db, "2021-03-17"); math.Abs(got-4) > 1e-4 {
		t.Fatalf("repaired 2021-03-17 calories = %v, want 4", got)
	}
	if got := dailyCalories(t, db, "2021-03-18"); math.Abs(got-5) > 1e-4 {
		t.Fatalf("conflict day calories = %v, want 5 (both kept)", got)
	}
	exercise := func(day string) *float64 {
		var v *float64
		if err := db.pool.QueryRow(ctx, `SELECT exercise_min::float8 FROM daily_scores WHERE date=$1`, day).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := exercise("2021-03-22"); v == nil || *v != 3 {
		t.Fatalf("survivor day exercise = %v, want 3", v)
	}
	if v := exercise("2021-03-23"); v != nil {
		t.Fatalf("emptied day exercise = %v, want NULL (not the retained duplicate)", *v)
	}
	var staleHours int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM hourly_metrics WHERE metric_name IN ('active_energy','apple_exercise_time')
		AND hour IN ('2021-03-16 20:00','2021-03-17 00:00','2021-03-23 00:00')`).Scan(&staleHours); err != nil {
		t.Fatal(err)
	}
	if staleHours != 0 {
		t.Fatalf("%d hourly cells of deleted renderings survived", staleHours)
	}
}

// Contract 6 already counts one rendering of a step instant; the survivor is
// that rendering, so the daily step total does not move.
func TestInstantDedupKeepsCountedStepRendering(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	seedPreV26Rows(t, db,
		dedupSeedRow{"step_count", "2021-03-16 19:00:00 +0100", dedupWatch, 40, time.Time{}},
		dedupSeedRow{"step_count", "2021-03-16 20:00:00 +0200", dedupWatch, 40, time.Time{}},
		dedupSeedRow{"step_count", "2021-03-16 23:30:00 +0100", dedupWatch, 10, time.Time{}},
		dedupSeedRow{"step_count", "2021-03-17 00:30:00 +0200", dedupWatch, 10, time.Time{}},
	)
	days := []string{"2021-03-16", "2021-03-17"}
	if err := db.UpsertRecentCache(days, false); err != nil {
		t.Fatal(err)
	}
	steps := func(day string) float64 {
		var v *float64
		if err := db.pool.QueryRow(ctx, `SELECT steps::float8 FROM daily_scores WHERE date=$1`, day).Scan(&v); err != nil || v == nil {
			return 0
		}
		return *v
	}
	b16, b17 := steps("2021-03-16"), steps("2021-03-17")
	if b16 != 50 {
		t.Fatalf("contract 6 steps before = %v / %v", b16, b17)
	}
	r := runDedup(t, db, InstantDedupOptions{Apply: true, Metrics: []string{"step_count"}})
	if r.RowsDeleted != 2 {
		t.Fatalf("deleted %d", r.RowsDeleted)
	}
	if err := db.RefreshChangedCache(ctx, days); err != nil {
		t.Fatal(err)
	}
	if a16, a17 := steps("2021-03-16"), steps("2021-03-17"); a16 != b16 || a17 != b17 {
		t.Fatalf("steps moved: %v/%v -> %v/%v", b16, b17, a16, a17)
	}
}

func TestInstantDedupRefusesDuringActiveImportAndHonoursLimit(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	seedPreV26Rows(t, db,
		dedupSeedRow{"active_energy", "2021-03-16 19:00:00 +0100", dedupWatch, 1, time.Time{}},
		dedupSeedRow{"active_energy", "2021-03-16 20:00:00 +0200", dedupWatch, 1, time.Time{}},
		dedupSeedRow{"active_energy", "2021-03-20 19:00:00 +0100", dedupWatch, 1, time.Time{}},
		dedupSeedRow{"active_energy", "2021-03-20 20:00:00 +0200", dedupWatch, 1, time.Time{}},
	)
	if _, err := db.pool.Exec(ctx, `INSERT INTO import_runs (origin, source_name, status) VALUES ('apple_health_xml','busy','running')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DedupInstantRenderings(ctx, InstantDedupOptions{Apply: true, From: "2021-03-01", To: "2021-03-31"}); err == nil {
		t.Fatal("apply ran beside an active import")
	}
	if _, err := db.pool.Exec(ctx, `UPDATE import_runs SET status='failed'`); err != nil {
		t.Fatal(err)
	}
	r := runDedup(t, db, InstantDedupOptions{Apply: true, LimitDays: 1})
	if r.RowsDeleted != 1 || !r.Stopped || r.ResumeFrom != "2021-03-17" {
		t.Fatalf("limited run = deleted %d stopped=%t resume=%s", r.RowsDeleted, r.Stopped, r.ResumeFrom)
	}
	r = runDedup(t, db, InstantDedupOptions{Apply: true, From: r.ResumeFrom, To: "2021-03-31"})
	if r.RowsDeleted != 1 || r.Stopped {
		t.Fatalf("resumed run = deleted %d stopped=%t", r.RowsDeleted, r.Stopped)
	}
}
