package storage

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestEffectiveUpsertPointsCollapsesRepeatsOutsideSleep(t *testing.T) {
	points := []MetricPoint{
		{MetricName: "heart_rate", Units: "count/min", Date: "2020-08-22 08:01:00 +0200", Qty: 60, Source: "Watch"},
		{MetricName: "heart_rate", Units: "count/min", Date: "2020-08-22 08:02:00 +0200", Qty: 70, Source: "Watch"},
		{MetricName: "heart_rate", Units: "count/min", Date: "2020-08-22 08:01:00 +0200", Qty: 61, Source: "Watch"},
		{MetricName: "heart_rate", Units: "count/min", Date: "2020-08-22 08:01:00 +0200", Qty: 62, Source: "Phone"},
		{MetricName: "sleep_total", Units: "hr", Date: "2020-08-22 00:00:00 +0200", Qty: 5, Source: "Watch"},
		{MetricName: "sleep_total", Units: "hr", Date: "2020-08-22 00:00:00 +0200", Qty: 0, Source: "Watch"},
		{MetricName: "heart_rate", Units: "count/min", Date: "2020-08-22 08:01:00 +0200", Qty: 63, Source: "Watch"},
	}
	got := effectiveUpsertPoints(points)
	want := []MetricPoint{
		normalizeStoredMetricPoint(points[6]), normalizeStoredMetricPoint(points[1]), normalizeStoredMetricPoint(points[3]),
		normalizeStoredMetricPoint(points[4]), normalizeStoredMetricPoint(points[5]),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("effective upserts:\n got %+v\nwant %+v", got, want)
	}
}

// Collapsing repeated keys must store exactly what one upsert per incoming
// point stores: archive rows (XML origin and import receipts), archive-sample
// copies, newer and older live receipts under every ordering, sleep guards
// and new keys, with repeats that change qty and units.
func TestCollapsedUpsertsMatchPerPointUpserts(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()

	receipt := func(contentType, kind, age string) int64 {
		t.Helper()
		var id int64
		if err := db.pool.QueryRow(ctx, `INSERT INTO health_records (content_type, payload, processing_kind, received_at)
			VALUES ($1, '{}', $2, now() - $3::interval) RETURNING id`, contentType, kind, age).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const contract2 = "application/json; metrics-contract=2"
	archiveReceipt := receipt("apple-health-import", "all", "30 days")
	xmlReceipt := receipt("application/json", "all", "20 days")
	older := receipt(contract2, "all", "10 days")
	sleepCandidates := receipt(contract2, "sleep_candidates", "9 days")
	current := receipt(contract2, "history", "5 days")
	newer := receipt(contract2, "all", "1 day")

	const day = "2020-08-22"
	recent := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	seed := []struct {
		metric, units, date, source, origin string
		qty                                 float64
		record                              int64
	}{
		{"heart_rate", "count/min", day + " 08:01:00 +0200", "Watch", "live", 55, newer},
		{"heart_rate", "count/min", day + " 08:02:00 +0200", "Watch", "live", 56, older},
		{"heart_rate", "count/min", day + " 08:03:00 +0200", "Watch", "apple_health_xml", 57, xmlReceipt},
		{"heart_rate", "count/min", day + " 08:05:00 +0200", "Watch", "live", 58, archiveReceipt},
		{"heart_rate", "count/min", day + " 08:06:00 +0200", "Watch", "live", 59, sleepCandidates},
		{"step_count", "count", day + " 10:00:00 +0200", "iPhone", "apple_health_xml", 300, xmlReceipt},
		{"step_count", "count", day + " 11:00:00 +0200", "iPhone", "live", 200, archiveReceipt},
		{"step_count", "count", day + " 13:00:00 +0200", "iPhone", "live", 100, newer},
		{"active_energy", "kcal", day + " 09:00:00 +0200", "iPhone", "apple_health_xml", 40, xmlReceipt},
		{"sleep_total", "hr", day + " 00:00:00 +0200", "Watch", "live", 7, older},
		{"sleep_deep", "hr", day + " 00:00:00 +0200", "Watch", "apple_health_xml", 1, xmlReceipt},
		{"sleep_total", "hr", recent + " 00:00:00 +0200", "RingConn", "live", 6, older},
	}
	for _, p := range seed {
		if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points
			(health_record_id, metric_name, units, date, qty, source, origin, source_snapshot_at, received_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,
			        CASE WHEN $7='apple_health_xml' THEN now() - interval '20 days' END, now() - interval '20 days')`,
			p.record, p.metric, p.units, p.date, p.qty, p.source, p.origin); err != nil {
			t.Fatal(err)
		}
	}

	var points []MetricPoint
	repeat := func(metric, units, date, source string, qtys ...float64) {
		for _, qty := range qtys {
			points = append(points, MetricPoint{MetricName: metric, Units: units, Date: date, Qty: qty, Source: source})
		}
	}
	for _, minute := range []string{"01", "02", "03", "04", "05", "06"} {
		repeat("heart_rate", "count/min", day+" 08:"+minute+":00 +0200", "Watch", 60, 61, 62)
	}
	repeat("step_count", "count", day+" 10:00:00 +0200", "iPhone", 10, 20, 15)
	repeat("heart_rate", "count/min", day+" 08:01:00 +0200", "Watch", 64)
	repeat("step_count", "count", day+" 11:00:00 +0200", "iPhone", 30, 0)
	repeat("step_count", "count", day+" 12:00:00 +0200", "iPhone", 5, 6)
	repeat("step_count", "count", day+" 13:00:00 +0200", "iPhone", 7, 8)
	repeat("active_energy", "kcal", day+" 09:00:00 +0200", "iPhone", 3, 4)
	repeat("walking_speed", "km/hr", day+" 09:10:00 +0200", "iPhone", 4.5)
	repeat("walking_speed", "m/s", day+" 09:10:00 +0200", "iPhone", 1.25)
	repeat("sleep_total", "hr", day+" 00:00:00 +0200", "Watch", 5, 0, 2, 9)
	repeat("sleep_deep", "hr", day+" 00:00:00 +0200", "Watch", 0, 0.5, 0)
	repeat("sleep_total", "hr", recent+" 00:00:00 +0200", "RingConn", 9, 6.5, 2)
	repeat("heart_rate", "count/min", day+" 08:02:00 +0200", "Watch", 63)

	for _, ordering := range []ingestPointOrdering{ordinaryPointOrdering, deferredPointOrdering, coveredNightOrdering, deferredCoveredNightOrdering} {
		perPoint := make([]MetricPoint, len(points))
		for i, p := range points {
			perPoint[i] = normalizeStoredMetricPoint(p)
		}
		collapsed := effectiveUpsertPoints(points)
		if len(collapsed) >= len(perPoint) {
			t.Fatalf("no repeats collapsed: %d of %d", len(collapsed), len(perPoint))
		}
		want := upsertSnapshot(t, ctx, db, func(tx pgx.Tx) error {
			return perPointUpserts(ctx, tx, current, perPoint, ordering)
		})
		got := upsertSnapshot(t, ctx, db, func(tx pgx.Tx) error {
			return upsertPointsTx(ctx, tx, current, collapsed, ordering)
		})
		if !slices.Equal(got, want) {
			t.Fatalf("ordering %d: collapsed upserts differ\n got:\n%s\nwant:\n%s", ordering, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

// upsertSnapshot runs the upserts in a rolled-back transaction and returns
// every stored row. Times written in that transaction read as "now"; new rows
// carry their creation rank instead of their id.
func upsertSnapshot(t *testing.T, ctx context.Context, db *DB, upsert func(pgx.Tx) error) []string {
	t.Helper()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var before int64
	if err = tx.QueryRow(ctx, `SELECT COALESCE(max(id),0) FROM metric_points`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err = upsert(tx); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `SELECT concat_ws(' | ',
		    CASE WHEN id > $1 THEN 'new#' || rank() OVER (PARTITION BY id > $1 ORDER BY id) ELSE 'old#' || id END,
		    metric_name, date, source, units, qty::text, health_record_id, origin, quality, import_run_id,
		    CASE WHEN received_at = now() THEN 'now' ELSE received_at::text END,
		    CASE WHEN source_snapshot_at = now() THEN 'now' ELSE COALESCE(source_snapshot_at::text, 'null') END)
		FROM metric_points ORDER BY metric_name, date, source`, before)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestIngestTimeoutScalesWithPointsAndIsCapped(t *testing.T) {
	for _, tc := range []struct {
		points int
		want   time.Duration
	}{
		{0, 5 * time.Minute},
		{1000, 5*time.Minute + 5*time.Second},
		{112434, 5*time.Minute + 562170*time.Millisecond},
		{1_000_000, 30 * time.Minute},
	} {
		if got := ingestTimeout(tc.points); got != tc.want {
			t.Errorf("ingestTimeout(%d) = %s, want %s", tc.points, got, tc.want)
		}
	}
}

// perPointUpserts is the former path: the full statement, once per point.
func perPointUpserts(ctx context.Context, tx pgx.Tx, recordID int64, points []MetricPoint, ordering ingestPointOrdering) error {
	for _, p := range points {
		p = normalizeStoredMetricPoint(p)
		pointOrdering, archiveKey := pointUpsertParams(p, ordering)
		if _, err := tx.Exec(ctx, upsertMetricPointSQL, recordID, p.MetricName, p.Units, p.Date, p.Qty, p.Source, pointOrdering, archiveKey); err != nil {
			return err
		}
	}
	return nil
}

func TestEffectiveUpsertPointsKeepsArchiveAndOutOfRangeRepeats(t *testing.T) {
	points := []MetricPoint{
		{MetricName: "step_count", Units: "count", Date: "2020-08-22 09:00:00 +0100", Qty: 1, Source: "iPhone"},
		{MetricName: "step_count", Units: "count", Date: "2020-08-22 10:00:00 +0200", Qty: 2, Source: "iPhone"},
		{MetricName: "step_count", Units: "count", Date: "2020-08-22 09:00:00 +0100", Qty: 3, Source: "iPhone"},
		{MetricName: "zz_unknown_metric", Units: "x", Date: "2020-08-22 10:00:00 +0000", Qty: 1e100, Source: "iPhone"},
		{MetricName: "zz_unknown_metric", Units: "x", Date: "2020-08-22 10:00:00 +0000", Qty: 7, Source: "iPhone"},
		{MetricName: "heart_rate", Units: "count/min", Date: "2020-08-22 10:01:00 +0200", Qty: 60, Source: "Watch"},
		{MetricName: "heart_rate", Units: "count/min", Date: "2020-08-22 10:01:00 +0200", Qty: 61, Source: "Watch"},
	}
	got := effectiveUpsertPoints(points)
	var want []MetricPoint
	for _, p := range points[:5] {
		want = append(want, normalizeStoredMetricPoint(p))
	}
	want = append(want, normalizeStoredMetricPoint(points[6]))
	if !slices.Equal(got, want) {
		t.Fatalf("effective upserts:\n got %+v\nwant %+v", got, want)
	}
	for _, qty := range []float64{0, 1, -1, 3.4e38, -3.4e38, 1.2e-38} {
		if !fitsPostgresReal(qty) {
			t.Errorf("fitsPostgresReal(%g) = false", qty)
		}
	}
}

// Two renderings of one instant (A, B) with XML archive rows and an archive
// sample that is equivalent to A's archive row but stored under B. A legacy
// receipt older than the archive skips every live update, yet each repeat
// still runs the archived CTE: the first A refreshes the sample at B, B then
// overwrites it with its own value, and only the final A finds no equivalent
// sample left and creates one at A. Collapsing A would drop that row.
func TestArchiveSampleRepeatsMatchPerPointUpserts(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	var legacy, xml int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO health_records (content_type, payload, processing_kind, received_at)
		VALUES ('application/json', '{}', 'all', now() - interval '30 days') RETURNING id`).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(ctx, `INSERT INTO health_records (content_type, payload, processing_kind, received_at)
		VALUES ('application/json', '{}', 'all', now() - interval '20 days') RETURNING id`).Scan(&xml); err != nil {
		t.Fatal(err)
	}
	const a, b = "2020-08-22 09:00:00 +0100", "2020-08-22 10:00:00 +0200"
	for _, row := range []struct {
		metric, date string
		qty          float64
		snapshot     string
	}{
		{"step_count", a, 300, "20 days"},
		{"step_count", b, 400, "15 days"},
		{archiveSamplePrefix + "step_count", b, 300, "25 days"},
	} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points
			(health_record_id, metric_name, units, date, qty, source, origin, source_snapshot_at, received_at)
			VALUES ($1,$2,'count',$3,$4,'iPhone','apple_health_xml',now() - $5::interval,now() - $5::interval)`,
			xml, row.metric, row.date, row.qty, row.snapshot); err != nil {
			t.Fatal(err)
		}
	}
	points := []MetricPoint{
		{MetricName: "step_count", Units: "count", Date: a, Qty: 1, Source: "iPhone"},
		{MetricName: "step_count", Units: "count", Date: b, Qty: 2, Source: "iPhone"},
		{MetricName: "step_count", Units: "count", Date: a, Qty: 3, Source: "iPhone"},
	}
	for _, ordering := range []ingestPointOrdering{ordinaryPointOrdering, deferredPointOrdering} {
		want := upsertSnapshot(t, ctx, db, func(tx pgx.Tx) error {
			return perPointUpserts(ctx, tx, legacy, points, ordering)
		})
		got := upsertSnapshot(t, ctx, db, func(tx pgx.Tx) error {
			return upsertPointsTx(ctx, tx, legacy, effectiveUpsertPoints(points), ordering)
		})
		if !slices.Equal(got, want) {
			t.Fatalf("ordering %d: archive repeats differ\n got:\n%s\nwant:\n%s", ordering, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

// A quantity outside REAL range fails the receipt on the per-point path; a
// collapsed later repeat must not commit instead.
func TestOutOfRangeRepeatStillFailsUpserts(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	var record int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO health_records (content_type, payload, processing_kind)
		VALUES ('application/json; metrics-contract=2', '{}', 'history') RETURNING id`).Scan(&record); err != nil {
		t.Fatal(err)
	}
	points := []MetricPoint{
		{MetricName: "zz_unknown_metric", Units: "x", Date: "2020-08-22 10:00:00 +0000", Qty: 1e100, Source: "iPhone"},
		{MetricName: "zz_unknown_metric", Units: "x", Date: "2020-08-22 10:00:00 +0000", Qty: 7, Source: "iPhone"},
	}
	for name, run := range map[string]func(pgx.Tx) error{
		"per_point": func(tx pgx.Tx) error { return perPointUpserts(ctx, tx, record, points, ordinaryPointOrdering) },
		"collapsed": func(tx pgx.Tx) error {
			return upsertPointsTx(ctx, tx, record, effectiveUpsertPoints(points), ordinaryPointOrdering)
		},
	} {
		tx, err := db.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = run(tx)
		_ = tx.Rollback(ctx)
		if err == nil {
			t.Errorf("%s: upserts of an out-of-range quantity succeeded, want the REAL conversion error", name)
		}
	}
}

func TestEffectiveUpsertPointsKeepsArchiveTargetAndInvalidUnitRepeats(t *testing.T) {
	points := []MetricPoint{
		{MetricName: archiveSamplePrefix + "step_count", Units: "count", Date: "2026-01-01 01:00:00 +0000", Qty: 1, Source: "Watch"},
		{MetricName: "step_count", Units: "count", Date: "2026-01-01 01:00:00 +0000", Qty: 50, Source: "Watch"},
		{MetricName: archiveSamplePrefix + "step_count", Units: "count", Date: "2026-01-01 01:00:00 +0000", Qty: 2, Source: "Watch"},
		{MetricName: "heart_rate", Units: "bpm\x00", Date: "2026-01-01 10:05:00 +0000", Qty: 70, Source: "Watch"},
		{MetricName: "heart_rate", Units: "bpm", Date: "2026-01-01 10:05:00 +0000", Qty: 72, Source: "Watch"},
		{MetricName: "heart_rate", Units: "\xff", Date: "2026-01-01 10:06:00 +0000", Qty: 70, Source: "Watch"},
		{MetricName: "heart_rate", Units: "bpm", Date: "2026-01-01 10:06:00 +0000", Qty: 72, Source: "Watch"},
	}
	got := effectiveUpsertPoints(points)
	want := make([]MetricPoint, 0, len(points))
	for _, p := range points {
		want = append(want, normalizeStoredMetricPoint(p))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("effective upserts:\n got %+v\nwant %+v", got, want)
	}
	if validPostgresText("a\x00") || validPostgresText("\xff") || !validPostgresText("count/min") {
		t.Fatal("validPostgresText bounds")
	}
}
