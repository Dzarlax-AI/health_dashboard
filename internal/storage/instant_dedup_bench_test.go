package storage

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestInstantDedupBenchmark seeds HEALTH_INSTANT_DEDUP_BENCH_ROWS rows (a
// quarter of them +0200 copies of +0100 XML rows across eight metrics and
// ~2.5 years) and times the dry-run and apply windows.
func TestInstantDedupBenchmark(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("HEALTH_INSTANT_DEDUP_BENCH_ROWS"))
	if n <= 0 {
		t.Skip("set HEALTH_INSTANT_DEDUP_BENCH_ROWS to run")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	base := n * 3 / 4
	receipt := insertTestRawRecord(t, db, "dedup-bench")
	if _, err := db.pool.Exec(ctx, `UPDATE health_records SET content_type='apple-health-import' WHERE id=$1`, receipt); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	const series = `SELECT g, (ARRAY['active_energy','basal_energy_burned','apple_exercise_time','apple_stand_time',
		'flights_climbed','walking_running_distance','time_in_daylight','distance_cycling'])[g%8+1] AS metric_name,
		timestamp '2019-01-01' + (g/8) * interval '13 minutes' AS utc FROM generate_series(0,$1-1) g`
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id,metric_name,units,date,qty,source,origin,source_snapshot_at)
		SELECT $2, metric_name, 'u', to_char(utc + interval '1 hour','YYYY-MM-DD HH24:MI:SS')||' +0100', 1+(g%97), 'Apple Watch', 'apple_health_xml', timestamptz '2026-03-23'
		FROM (`+series+`) s`, base, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id,metric_name,units,date,qty,source,origin,source_snapshot_at)
		SELECT $2, metric_name, 'u', to_char(utc + interval '2 hour','YYYY-MM-DD HH24:MI:SS')||' +0200', 1+(g%97), 'Apple Watch', 'apple_health_xml', timestamptz '2026-07-03'
		FROM (`+series+`) s WHERE g%3=0`, base, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO health_records (automation_name,content_type,payload)
		SELECT 'dedup-bench-receipt', 'test', '{}' FROM generate_series(1,20000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `ANALYZE metric_points; ANALYZE health_records`); err != nil {
		t.Fatal(err)
	}
	total := countPoints(t, db)
	t.Logf("seeded %d rows (%d duplicates) in %s", total, total-base, time.Since(started).Round(time.Millisecond))

	for _, days := range []int{1, 7, 31} {
		started = time.Now()
		r, err := db.DedupInstantRenderings(ctx, InstantDedupOptions{BatchDays: days, SampleDays: 3, ExampleLimit: 5})
		if err != nil {
			t.Fatal(err)
		}
		var rows int64
		for _, m := range r.Metrics {
			rows += m.RowsDeleted
		}
		t.Logf("dry-run batch-days=%d: windows=%d would delete %d rows in %s", days, r.Windows, rows, time.Since(started).Round(time.Millisecond))
		if rows != int64(total-base) {
			t.Fatalf("dry-run found %d duplicate rows, want %d", rows, total-base)
		}
	}

	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	from, to := time.Date(2020, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2020, 6, 2, 0, 0, 0, 0, time.UTC)
	metrics := []string{"active_energy", "apple_exercise_time", "apple_stand_time", "basal_energy_burned",
		"distance_cycling", "flights_climbed", "time_in_daylight", "walking_running_distance"}
	rows, err := tx.Query(ctx, `EXPLAIN (ANALYZE, BUFFERS OFF) `+instantDedupDryRunSQL(), metrics, from, to)
	if err != nil {
		t.Fatal(err)
	}
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	rows.Close()
	_ = tx.Rollback(ctx)
	if !strings.Contains(plan.String(), metricPointInstantIndex) {
		t.Fatalf("window plan does not use %s:\n%s", metricPointInstantIndex, plan.String())
	}
	t.Logf("one-day window plan:\n%s", plan.String())

	started = time.Now()
	r, err := db.DedupInstantRenderings(ctx, InstantDedupOptions{Apply: true, BatchDays: 1, BackupTable: "instant_dedup_bench_backup"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("apply batch-days=1: windows=%d applied=%d deleted=%d refreshed=%d dirty_dates=%d in %s",
		r.Windows, r.WindowsApplied, r.RowsDeleted, r.SurvivorsRefreshed, r.DirtyDates, time.Since(started).Round(time.Millisecond))
	if got := countPoints(t, db); got != base {
		t.Fatalf("rows after apply = %d, want %d", got, base)
	}
	started = time.Now()
	r, err = db.DedupInstantRenderings(ctx, InstantDedupOptions{BatchDays: 31})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("post-apply dry-run batch-days=31: windows=%d in %s", r.Windows, time.Since(started).Round(time.Millisecond))
}
