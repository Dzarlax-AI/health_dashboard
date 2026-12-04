package storage

import (
	"context"
	"strings"
	"testing"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// The indexed instant must agree with aggregate contract 6's step instant for
// every rendering, and must never fail on malformed text (it is evaluated by
// every metric_points INSERT through the index).
func TestMetricInstantMatchesStepInstantAndNeverFails(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	values := []string{
		"2021-03-16 19:06:32 +0100", "2021-03-16 20:06:32 +0200", "2021-10-31 02:30:00 +0100",
		"2021-10-31 02:30:00 +0200", "2020-02-29 23:30:00 -0130", "2000-02-29 00:00:00 +0000",
		"2026-07-01 10:00:00 +0545", "1900-02-29 00:00:00 +0000", "2021-02-30 10:00:00 +0100",
		"2021-04-31 01:00:00 +0200", "0000-01-01 00:00:00 +0000", "2021-03-16 24:00:00 +0100",
		"2021-03-16 19:06:32", "2021-03-16", "junk", "",
	}
	var mismatches []string
	err := db.pool.QueryRow(context.Background(), `SELECT coalesce(array_agg(d), '{}') FROM (
		SELECT d, `+metricInstantSQL("d")+` AS a, `+dbtmetrics.StepInstantSQL("d")+` AS b
		FROM unnest($1::text[]) d) x WHERE a IS DISTINCT FROM b`, values).Scan(&mismatches)
	if err != nil {
		t.Fatalf("evaluate instants: %v", err)
	}
	if len(mismatches) > 0 {
		t.Fatalf("metric instant differs from step instant for %v", mismatches)
	}
	var instant time.Time
	if err := db.pool.QueryRow(context.Background(), `SELECT `+metricInstantSQL("$1::text"), "2020-02-29 23:30:00 -0130").Scan(&instant); err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2020, 3, 1, 1, 0, 0, 0, time.UTC); !instant.Equal(want) {
		t.Fatalf("instant = %v, want %v", instant, want)
	}
}

func TestMetricInstantIndexMatchesContractAndServesLookup(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	var key string
	if err := db.pool.QueryRow(ctx, `SELECT pg_get_indexdef(to_regclass($1), 2, true)`, metricPointInstantIndex).Scan(&key); err != nil {
		t.Fatalf("read index definition: %v", err)
	}
	if got := canonicalCatalogExpression(key); got != metricInstantIndexKey {
		t.Fatalf("catalog key = %q, want contract key %q", got, metricInstantIndexKey)
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan=off`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `EXPLAIN SELECT 1 FROM metric_points eq WHERE eq.metric_name='active_energy' AND `+
		metricInstantSQL("eq.date")+`=`+metricInstantSQL("'2021-03-16 20:06:32 +0200'::text"))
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
	if !strings.Contains(plan.String(), metricPointInstantIndex) {
		t.Fatalf("instant lookup does not use %s:\n%s", metricPointInstantIndex, plan.String())
	}
}

func TestXMLReexportFromAnotherDSTSeasonKeepsOneObservation(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	winter := []MetricPoint{
		{MetricName: "active_energy", Units: "kcal", Date: "2021-03-16 19:06:32 +0100", Qty: 1.25, Source: watch},
		// The +0200 rendering crosses midnight and moves the day key.
		{MetricName: "active_energy", Units: "kcal", Date: "2021-03-16 23:30:00 +0100", Qty: 0.5, Source: watch},
		{MetricName: "step_count", Units: "count", Date: "2021-03-16 19:06:32 +0100", Qty: 40, Source: watch},
	}
	summer := make([]MetricPoint, len(winter))
	for i, p := range winter {
		summer[i] = p
		summer[i].Date = shiftRendering(t, p.Date, "+0200")
	}
	if summer[1].Date != "2021-03-17 00:30:00 +0200" {
		t.Fatalf("test rendering = %q", summer[1].Date)
	}
	commitTestXML(t, db, "xml-winter", winter, time.Now().Add(-time.Hour))
	commitTestXML(t, db, "xml-summer", summer, time.Now())
	commitTestXML(t, db, "xml-summer-again", summer, time.Now().Add(time.Minute))

	for _, p := range winter {
		assertPointState(t, db, p.MetricName, p.Date, watch, p.Qty, appleHealthXMLOrigin)
	}
	for _, p := range summer {
		assertPointMissing(t, db, p.MetricName, p.Date, watch)
	}
	assertMetricRows(t, db, "active_energy", watch, 2)
	assertMetricRows(t, db, "step_count", watch, 1)

	// Contract 6 identity includes the quantity: a different value at the
	// same instant stays a distinct observation, as the aggregate counts it.
	corrected := []MetricPoint{summer[0]}
	corrected[0].Qty = 1.5
	commitTestXML(t, db, "xml-corrected", corrected, time.Now().Add(2*time.Minute))
	assertPointState(t, db, "active_energy", winter[0].Date, watch, 1.25, appleHealthXMLOrigin)
	assertPointState(t, db, "active_energy", summer[0].Date, watch, 1.5, appleHealthXMLOrigin)
	assertMetricRows(t, db, "active_energy", watch, 3)
}

// A newer export of the same observation refreshes the stored row's snapshot;
// an older export does not replace a newer one. The stored text is kept.
func TestXMLSnapshotPrecedenceAcrossRenderings(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	summer := []MetricPoint{{MetricName: "heart_rate", Units: "count/min", Date: "2021-03-16 20:06:32 +0200", Qty: 61, Source: watch}}
	winter := []MetricPoint{{MetricName: "heart_rate", Units: "count/min", Date: "2021-03-16 19:06:32 +0100", Qty: 61, Source: watch}}
	newer := commitTestXML(t, db, "xml-newer", summer, time.Now())
	older := commitTestXML(t, db, "xml-older", winter, time.Now().Add(-time.Hour))
	assertMetricRows(t, db, "heart_rate", watch, 1)
	assertImportRun(t, db, "heart_rate", summer[0].Date, watch, newer.ImportRunID)
	if older.InsertedPoints != 0 || older.SkippedPoints != 1 {
		t.Fatalf("older export counters = %+v, want the point skipped", older)
	}
	latest := commitTestXML(t, db, "xml-latest", winter, time.Now().Add(time.Hour))
	assertMetricRows(t, db, "heart_rate", watch, 1)
	assertImportRun(t, db, "heart_rate", summer[0].Date, watch, latest.ImportRunID)
}

// A UTC rendering keeps aggregate contract 6 read-time alias semantics: both
// rows are retained so a correction of either can end the equivalence.
func TestUTCRenderingIsNotMergedOnWrite(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	commitTestXML(t, db, "xml-utc", []MetricPoint{{MetricName: "active_energy", Units: "kcal", Date: "2021-03-16 18:06:32 +0000", Qty: 1, Source: watch}}, time.Now())
	commitTestXML(t, db, "xml-local", []MetricPoint{{MetricName: "active_energy", Units: "kcal", Date: "2021-03-16 19:06:32 +0100", Qty: 1, Source: watch}}, time.Now().Add(time.Minute))
	assertMetricRows(t, db, "active_energy", watch, 2)
}

func TestXMLImportOfSameExportTwiceIsIdempotent(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	points := []MetricPoint{
		{MetricName: "basal_energy_burned", Units: "kcal", Date: "2023-01-10 08:00:00 +0100", Qty: 2, Source: "Apple Watch"},
		{MetricName: "basal_energy_burned", Units: "kcal", Date: "2023-01-10 08:01:00 +0100", Qty: 3, Source: "Apple Watch"},
	}
	commitTestXML(t, db, "xml-a", points, time.Now())
	counters := commitTestXML(t, db, "xml-b", points, time.Now().Add(time.Minute))
	if counters.InsertedPoints != 0 || counters.UpdatedPoints != 2 {
		t.Fatalf("second import counters = %+v, want 0 inserted / 2 updated", counters)
	}
	assertMetricRows(t, db, "basal_energy_burned", "Apple Watch", 2)
}

func TestRepeatedAutumnWallHourStaysTwoObservations(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	// Exported in summer: the two physical 02:30 occurrences of 2021-10-31.
	summer := []MetricPoint{
		{MetricName: "active_energy", Units: "kcal", Date: "2021-10-31 02:30:00 +0200", Qty: 1, Source: watch},
		{MetricName: "active_energy", Units: "kcal", Date: "2021-10-31 02:30:00 +0100", Qty: 2, Source: watch},
	}
	commitTestXML(t, db, "xml-summer", summer, time.Now().Add(-time.Hour))
	assertMetricRows(t, db, "active_energy", watch, 2)
	// Exported in winter: 00:30Z renders as 01:30 +0100 (same instant as the
	// first row) and 01:30Z as 02:30 +0100 (exact text of the second row).
	winter := []MetricPoint{
		{MetricName: "active_energy", Units: "kcal", Date: "2021-10-31 01:30:00 +0100", Qty: 1, Source: watch},
		{MetricName: "active_energy", Units: "kcal", Date: "2021-10-31 02:30:00 +0100", Qty: 2, Source: watch},
	}
	commitTestXML(t, db, "xml-winter", winter, time.Now())
	assertMetricRows(t, db, "active_energy", watch, 2)
	assertPointState(t, db, "active_energy", "2021-10-31 02:30:00 +0200", watch, 1, appleHealthXMLOrigin)
	assertPointState(t, db, "active_energy", "2021-10-31 02:30:00 +0100", watch, 2, appleHealthXMLOrigin)

	// Live ingest of the same two physical hours keeps them separate as well.
	recordID := insertTestRawRecord(t, db, "live-autumn")
	if err := db.InsertPoints(recordID, []MetricPoint{
		{MetricName: "heart_rate", Units: "count/min", Date: "2021-10-31 02:30:00 +0200", Qty: 60, Source: watch},
		{MetricName: "heart_rate", Units: "count/min", Date: "2021-10-31 02:30:00 +0100", Qty: 61, Source: watch},
	}); err != nil {
		t.Fatalf("insert live autumn points: %v", err)
	}
	assertMetricRows(t, db, "heart_rate", watch, 2)
}

func TestLiveIngestReusesStoredRenderingOfSameInstant(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	insert := func(name, date string, qty float64, source string) {
		t.Helper()
		id := insertTestRawRecord(t, db, name)
		if err := db.InsertPoints(id, []MetricPoint{{MetricName: "heart_rate", Units: "count/min", Date: date, Qty: qty, Source: source}}); err != nil {
			t.Fatal(err)
		}
	}
	insert("live-first", "2026-03-16 19:06:32 +0100", 60, watch)
	insert("live-repeat", "2026-03-16 20:06:32 +0200", 60, watch)
	assertPointState(t, db, "heart_rate", "2026-03-16 19:06:32 +0100", watch, 60, "live")
	assertPointMissing(t, db, "heart_rate", "2026-03-16 20:06:32 +0200", watch)
	assertMetricRows(t, db, "heart_rate", watch, 1)

	// A different quantity is a distinct contract 6 observation.
	insert("live-other-value", "2026-03-16 20:06:32 +0200", 62, watch)
	assertPointState(t, db, "heart_rate", "2026-03-16 20:06:32 +0200", watch, 62, "live")
	assertMetricRows(t, db, "heart_rate", watch, 2)

	// Another source at the same instant is a distinct observation.
	insert("live-other-source", "2026-03-16 21:06:32 +0300", 60, "RingConn")
	assertPointState(t, db, "heart_rate", "2026-03-16 21:06:32 +0300", "RingConn", 60, "live")
}

// XML archive samples and live rows are different contract 6 grains; their
// exact-key precedence is unchanged and a different rendering is not merged.
func TestXMLAndLiveGrainsAreNotMergedAcrossRenderings(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	live := insertTestRawRecord(t, db, "live-before")
	if err := db.InsertPoints(live, []MetricPoint{{MetricName: "heart_rate", Units: "count/min", Date: "2026-07-01 10:00:00 +0200", Qty: 60, Source: watch}}); err != nil {
		t.Fatal(err)
	}
	commitTestXML(t, db, "xml-1", []MetricPoint{{MetricName: "heart_rate", Units: "count/min", Date: "2026-07-01 09:00:00 +0100", Qty: 60, Source: watch}}, time.Now().Add(time.Minute))
	assertPointState(t, db, "heart_rate", "2026-07-01 10:00:00 +0200", watch, 60, "live")
	assertPointState(t, db, "heart_rate", "2026-07-01 09:00:00 +0100", watch, 60, appleHealthXMLOrigin)
}

func TestCatalogXMLArchiveSampleReusesStoredRendering(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	archived := archiveSamplePrefix + "step_count"
	winter := []MetricPoint{{MetricName: "step_count", Units: "count", Date: "2021-03-16 19:00:00 +0100", Qty: 120, Source: watch}}
	summer := []MetricPoint{{MetricName: "step_count", Units: "count", Date: "2021-03-16 20:00:00 +0200", Qty: 120, Source: watch}}
	for i, batch := range [][]MetricPoint{winter, summer} {
		session, err := db.BeginAppleHealthXMLImport(ImportOptions{SourceName: "catalog-xml", SnapshotAt: time.Now().Add(time.Duration(i) * time.Minute), CatalogNormalized: true, UnverifiedCoverage: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := session.AddPoints(batch); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Commit(); err != nil {
			t.Fatalf("commit catalog import %d: %v", i, err)
		}
	}
	assertMetricRows(t, db, "step_count", watch, 1)
	assertMetricRows(t, db, archived, watch, 1)
	assertPointState(t, db, archived, winter[0].Date, watch, 120, appleHealthXMLOrigin)
}

// With verified coverage, an archive copy resolved to a stored rendering must
// survive the covered-row deletion even when its base row was not resolved
// (here the stored base value differs, so the base keeps the wire date).
func TestVerifiedCoverageKeepsResolvedArchiveRendering(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const watch = "Apple Watch"
	archived := archiveSamplePrefix + "step_count"
	winter := []MetricPoint{{MetricName: "step_count", Units: "count", Date: "2021-03-16 19:00:00 +0100", Qty: 120, Source: watch}}
	summer := []MetricPoint{{MetricName: "step_count", Units: "count", Date: "2021-03-16 20:00:00 +0200", Qty: 120, Source: watch}}
	commit := func(i int, batch []MetricPoint) {
		t.Helper()
		session, err := db.BeginAppleHealthXMLImport(ImportOptions{SourceName: "catalog-xml", SnapshotAt: time.Now().Add(time.Duration(i) * time.Minute), CatalogNormalized: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := session.AddPoints(batch); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Commit(); err != nil {
			t.Fatalf("commit catalog import %d: %v", i, err)
		}
	}
	commit(0, winter)
	if _, err := db.pool.Exec(ctx, `UPDATE metric_points SET qty=999 WHERE metric_name='step_count' AND date=$1`, winter[0].Date); err != nil {
		t.Fatal(err)
	}
	commit(1, summer)
	assertMetricRows(t, db, archived, watch, 1)
	assertPointState(t, db, archived, winter[0].Date, watch, 120, appleHealthXMLOrigin)
}

func assertImportRun(t *testing.T, db *DB, metric, date, source string, want int64) {
	t.Helper()
	var got int64
	if err := db.pool.QueryRow(context.Background(), `SELECT import_run_id FROM metric_points WHERE metric_name=$1 AND date=$2 AND source=$3`, metric, date, source).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("%s/%s import_run_id = %d, want %d", metric, date, got, want)
	}
}

func commitTestXML(t *testing.T, db *DB, name string, points []MetricPoint, snapshot time.Time) ImportCounters {
	t.Helper()
	session, err := db.BeginAppleHealthXMLImport(ImportOptions{SourceName: name, SnapshotAt: snapshot, UnverifiedCoverage: true})
	if err != nil {
		t.Fatalf("begin %s: %v", name, err)
	}
	if err := session.AddPoints(points); err != nil {
		t.Fatalf("stage %s: %v", name, err)
	}
	counters, err := session.Commit()
	if err != nil {
		t.Fatalf("commit %s: %v", name, err)
	}
	return counters
}

func assertMetricRows(t *testing.T, db *DB, metric, source string, want int) {
	t.Helper()
	var got int
	if err := db.pool.QueryRow(context.Background(), `SELECT count(*) FROM metric_points WHERE metric_name=$1 AND source=$2`, metric, source).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("%s/%s rows = %d, want %d", metric, source, got, want)
	}
}

func shiftRendering(t *testing.T, date, offset string) string {
	t.Helper()
	at, err := time.Parse("2006-01-02 15:04:05 -0700", date)
	if err != nil {
		t.Fatal(err)
	}
	zone, err := time.Parse("-0700", offset)
	if err != nil {
		t.Fatal(err)
	}
	_, seconds := zone.Zone()
	return at.In(time.FixedZone("", seconds)).Format("2006-01-02 15:04:05 -0700")
}

func insertTestReceipt(t *testing.T, db *DB, name, contentType string, points ...MetricPoint) int64 {
	t.Helper()
	id := insertTestRawRecord(t, db, name)
	if _, err := db.pool.Exec(context.Background(), `UPDATE health_records SET content_type=$2 WHERE id=$1`, id, contentType); err != nil {
		t.Fatal(err)
	}
	if len(points) > 0 {
		if err := db.InsertPoints(id, points); err != nil {
			t.Fatalf("insert %s: %v", name, err)
		}
	}
	return id
}

// The accepted points returned to the handler carry the stored rendering they
// were written under, with or without nightly points in the batch.
func TestInsertAcceptedPointsReturnsWrittenRenderings(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	stored := MetricPoint{MetricName: "heart_rate", Units: "count/min", Date: "2026-03-16 23:30:00 +0100", Qty: 60, Source: watch}
	insertTestReceipt(t, db, "live-first", "test", stored)
	repeat := stored
	repeat.Date = "2026-03-17 00:30:00 +0200"
	other := MetricPoint{MetricName: "heart_rate", Units: "count/min", Date: "2026-03-17 08:00:00 +0200", Qty: 70, Source: watch}
	id := insertTestRawRecord(t, db, "live-repeat")
	points, dates, err := db.InsertAcceptedPointsWithDates(id, []MetricPoint{repeat, other}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 2 || points[0].Date != stored.Date || points[1].Date != other.Date {
		t.Fatalf("returned points = %+v, want the stored rendering then the new one", points)
	}
	if strings.Join(dates, ",") != "2026-03-16,2026-03-17" {
		t.Fatalf("cache dates = %v, want the written days", dates)
	}
	assertMetricRows(t, db, "heart_rate", watch, 2)
}

// Coverage is the set of days the export itself rendered. A key rewritten to
// a stored rendering on the previous day must not extend verified coverage to
// that day and delete its other rows.
func TestVerifiedCoverageUsesExportRenderedDay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	commit := func(name string, points []MetricPoint, snapshot time.Time) {
		t.Helper()
		session, err := db.BeginAppleHealthXMLImport(ImportOptions{SourceName: name, SnapshotAt: snapshot})
		if err != nil {
			t.Fatal(err)
		}
		if err := session.AddPoints(points); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Commit(); err != nil {
			t.Fatalf("commit %s: %v", name, err)
		}
	}
	winter := []MetricPoint{
		{MetricName: "active_energy", Units: "kcal", Date: "2021-03-16 10:00:00 +0100", Qty: 2, Source: watch},
		{MetricName: "active_energy", Units: "kcal", Date: "2021-03-16 23:30:00 +0100", Qty: 1, Source: watch},
		{MetricName: "active_energy", Units: "kcal", Date: "2021-03-17 05:00:00 +0100", Qty: 3, Source: watch},
	}
	commit("xml-winter", winter, time.Now().Add(-time.Hour))
	// The summer export covers only 2021-03-17 in its own rendering and no
	// longer contains the 05:00 sample.
	commit("xml-summer", []MetricPoint{{MetricName: "active_energy", Units: "kcal", Date: "2021-03-17 00:30:00 +0200", Qty: 1, Source: watch}}, time.Now())

	assertPointState(t, db, "active_energy", winter[0].Date, watch, 2, appleHealthXMLOrigin)
	assertPointState(t, db, "active_energy", winter[1].Date, watch, 1, appleHealthXMLOrigin)
	assertPointMissing(t, db, "active_energy", winter[2].Date, watch)
	assertPointMissing(t, db, "active_energy", "2021-03-17 00:30:00 +0200", watch)
	var coverage []string
	if err := db.pool.QueryRow(context.Background(), `SELECT array_agg(c.local_date) FROM import_run_coverage c
		JOIN import_runs r ON r.id=c.import_run_id WHERE r.source_name='xml-summer'`).Scan(&coverage); err != nil {
		t.Fatal(err)
	}
	if strings.Join(coverage, ",") != "2021-03-17" {
		t.Fatalf("summer coverage = %v, want the export-rendered day", coverage)
	}
}

// Two staged keys resolving to one archive rendering must not make the archive
// upsert affect a row twice. The base rows stay separate here because a live
// row replaced the stored base rendering (another contract 6 grain).
func TestArchiveRenderingsResolvingToOneRowAreUpsertedOnce(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	archived := archiveSamplePrefix + "step_count"
	catalog := func(name string, points []MetricPoint, snapshot time.Time) {
		t.Helper()
		session, err := db.BeginAppleHealthXMLImport(ImportOptions{SourceName: name, SnapshotAt: snapshot, CatalogNormalized: true, UnverifiedCoverage: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := session.AddPoints(points); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Commit(); err != nil {
			t.Fatalf("commit %s: %v", name, err)
		}
	}
	stored := MetricPoint{MetricName: "step_count", Units: "count", Date: "2021-03-16 19:00:00 +0100", Qty: 120, Source: watch}
	catalog("xml-winter", []MetricPoint{stored}, time.Now().Add(-time.Hour))
	insertTestReceipt(t, db, "live-over-xml", "test", stored)
	assertPointState(t, db, "step_count", stored.Date, watch, 120, "live")

	a, b := stored, stored
	a.Date, b.Date = "2021-03-16 20:00:00 +0200", "2021-03-16 21:00:00 +0300"
	catalog("xml-two-renderings", []MetricPoint{a, b}, time.Now())
	assertMetricRows(t, db, archived, watch, 1)
	assertPointState(t, db, archived, stored.Date, watch, 120, appleHealthXMLOrigin)
}

func TestLiveEquivalentRenderingEdgeCases(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	hr := func(date string, qty float64) MetricPoint {
		return MetricPoint{MetricName: "heart_rate", Units: "count/min", Date: date, Qty: qty, Source: watch}
	}

	// Several renderings of one stored observation in one batch all reuse it.
	insertTestReceipt(t, db, "live-stored", "test", hr("2026-03-16 19:06:32 +0100", 60))
	insertTestReceipt(t, db, "live-batch", "test", hr("2026-03-16 20:06:32 +0200", 60), hr("2026-03-16 21:06:32 +0300", 60))
	assertMetricRows(t, db, "heart_rate", watch, 1)

	// A flagged stored row is not an observation contract 6 counts.
	insertTestReceipt(t, db, "live-suspect", "test", hr("2026-03-18 10:00:00 +0100", 61))
	if _, err := db.pool.Exec(context.Background(), `UPDATE metric_points SET quality='suspect' WHERE metric_name='heart_rate' AND date='2026-03-18 10:00:00 +0100'`); err != nil {
		t.Fatal(err)
	}
	insertTestReceipt(t, db, "live-after-suspect", "test", hr("2026-03-18 11:00:00 +0200", 61))
	assertPointState(t, db, "heart_rate", "2026-03-18 11:00:00 +0200", watch, 61, "live")

	// Different units are a different observation.
	insertTestReceipt(t, db, "live-units", "test", MetricPoint{MetricName: "test_gauge", Units: "a", Date: "2026-03-19 10:00:00 +0100", Qty: 62, Source: watch})
	insertTestReceipt(t, db, "live-other-units", "test", MetricPoint{MetricName: "test_gauge", Units: "b", Date: "2026-03-19 11:00:00 +0200", Qty: 62, Source: watch})
	assertPointState(t, db, "test_gauge", "2026-03-19 11:00:00 +0200", watch, 62, "live")

	// A stored row without a source does not absorb a sourced rendering.
	insertTestReceipt(t, db, "live-nosource", "test", MetricPoint{MetricName: "respiratory_rate", Units: "count/min", Date: "2026-03-20 10:00:00 +0100", Qty: 14})
	if _, err := db.pool.Exec(context.Background(), `UPDATE metric_points SET source=NULL WHERE metric_name='respiratory_rate'`); err != nil {
		t.Fatal(err)
	}
	insertTestReceipt(t, db, "live-sourced", "test", MetricPoint{MetricName: "respiratory_rate", Units: "count/min", Date: "2026-03-20 11:00:00 +0200", Qty: 14, Source: watch})
	assertPointState(t, db, "respiratory_rate", "2026-03-20 11:00:00 +0200", watch, 14, "live")
}

// A metrics-contract=2 hour sum of zero is a counted observation, so its other
// rendering is merged; a legacy live zero is not counted and stays separate.
func TestHourSumZeroRenderingIsMerged(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	const v2 = "application/json; metrics-contract=2"
	energy := func(date string) MetricPoint {
		return MetricPoint{MetricName: "active_energy", Units: "kcal", Date: date, Qty: 0, Source: watch}
	}
	insertTestReceipt(t, db, "v2-first", v2, energy("2026-03-16 19:00:00 +0100"))
	insertTestReceipt(t, db, "v2-repeat", v2, energy("2026-03-16 20:00:00 +0200"))
	assertMetricRows(t, db, "active_energy", watch, 1)
	assertPointMissing(t, db, "active_energy", "2026-03-16 20:00:00 +0200", watch)

	insertTestReceipt(t, db, "legacy-first", "test", energy("2026-03-17 19:00:00 +0100"))
	insertTestReceipt(t, db, "legacy-repeat", "test", energy("2026-03-17 20:00:00 +0200"))
	assertMetricRows(t, db, "active_energy", watch, 3)
}

// A batch that corrects the stored key and also repeats the old value under
// another rendering must keep both quantities (live and XML).
func TestSameBatchCorrectionKeepsBothQuantities(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	stored := "2026-03-16 19:06:32 +0100"
	other := "2026-03-16 20:06:32 +0200"
	first := insertTestRawRecord(t, db, "live-first")
	if err := db.InsertPoints(first, []MetricPoint{{MetricName: "heart_rate", Units: "count/min", Date: stored, Qty: 60, Source: watch}}); err != nil {
		t.Fatal(err)
	}
	batch := insertTestRawRecord(t, db, "live-batch")
	if err := db.InsertPoints(batch, []MetricPoint{
		{MetricName: "heart_rate", Units: "count/min", Date: stored, Qty: 62, Source: watch},
		{MetricName: "heart_rate", Units: "count/min", Date: other, Qty: 60, Source: watch},
	}); err != nil {
		t.Fatal(err)
	}
	assertPointState(t, db, "heart_rate", stored, watch, 62, "live")
	assertPointState(t, db, "heart_rate", other, watch, 60, "live")

	const steps = "step_count"
	xmlStored := "2021-03-16 19:00:00 +0100"
	xmlOther := "2021-03-16 20:00:00 +0200"
	commitTestXML(t, db, "xml-first", []MetricPoint{{MetricName: steps, Units: "count", Date: xmlStored, Qty: 120, Source: watch}}, time.Now())
	commitTestXML(t, db, "xml-correction", []MetricPoint{
		{MetricName: steps, Units: "count", Date: xmlStored, Qty: 130, Source: watch},
		{MetricName: steps, Units: "count", Date: xmlOther, Qty: 120, Source: watch},
	}, time.Now().Add(time.Minute))
	assertPointState(t, db, steps, xmlStored, watch, 130, appleHealthXMLOrigin)
	assertPointState(t, db, steps, xmlOther, watch, 120, appleHealthXMLOrigin)
}

// Repeated rows of one incoming text key in a live batch resolve as one key:
// the last value is effective and lands on the stored rendering, and the
// superseded value does not survive as a separate observation.
func TestLiveBatchRepeatedKeyResolvesByEffectiveValue(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	stored := "2026-03-16 19:06:32 +0100"
	other := "2026-03-16 20:06:32 +0200"
	first := insertTestRawRecord(t, db, "live-first")
	if err := db.InsertPoints(first, []MetricPoint{{MetricName: "heart_rate", Units: "count/min", Date: stored, Qty: 60, Source: watch}}); err != nil {
		t.Fatal(err)
	}
	batch := insertTestRawRecord(t, db, "live-batch")
	if err := db.InsertPoints(batch, []MetricPoint{
		{MetricName: "heart_rate", Units: "count/min", Date: other, Qty: 62, Source: watch},
		{MetricName: "heart_rate", Units: "count/min", Date: other, Qty: 60, Source: watch},
	}); err != nil {
		t.Fatal(err)
	}
	assertPointState(t, db, "heart_rate", stored, watch, 60, "live")
	assertPointMissing(t, db, "heart_rate", other, watch)
	assertMetricRows(t, db, "heart_rate", watch, 1)
}
