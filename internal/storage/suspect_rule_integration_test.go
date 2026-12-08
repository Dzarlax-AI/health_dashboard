package storage

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"testing"
	"time"
)

// suspectFixtureDay is the local date `offset` days after 2026-08-01. The
// fixtures sit more than SuspectSweepDays before the real today so the
// ingest-time check leaves them alone and only the sweep under test flags.
func suspectFixtureDay(offset int) string {
	return time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, offset).Format(time.DateOnly)
}

func insertSuspectFixture(t *testing.T, db *DB, points []MetricPoint) {
	t.Helper()
	id := insertTestRawRecord(t, db, "suspect-fixture")
	if _, _, err := db.InsertAcceptedPointsWithDates(id, points, nil); err != nil {
		t.Fatalf("insert fixture: %v", err)
	}
	var flagged int
	if err := db.pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM metric_points WHERE quality<>'ok'`).Scan(&flagged); err != nil {
		t.Fatal(err)
	}
	if flagged != 0 {
		t.Fatalf("fixture ingest flagged %d points, want none", flagged)
	}
}

func suspectQuality(t *testing.T, db *DB, metric, date, source string) string {
	t.Helper()
	var q string
	if err := db.pool.QueryRow(context.Background(), `SELECT quality FROM metric_points WHERE metric_name=$1 AND date=$2 AND source=$3`,
		metric, date, source).Scan(&q); err != nil {
		t.Fatalf("quality of %s %s %s: %v", metric, date, source, err)
	}
	return q
}

// meanSD is the sample mean and SD, as AVG/STDDEV in Postgres.
func meanSD(values []float64) (float64, float64) {
	var sum float64
	for _, v := range values {
		sum += v
	}
	mean := sum / float64(len(values))
	var ss float64
	for _, v := range values {
		ss += (v - mean) * (v - mean)
	}
	return mean, math.Sqrt(ss / float64(len(values)-1))
}

// Two outliers on the same date widened the old baseline, which included the
// tested points themselves, enough to hide both. The leave-date-out baseline
// flags both and leaves the ordinary points ok.
func TestSuspectLeaveDateOutFlagsSameDayCluster(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const metric, watch = "wrist_temperature", "Apple Watch"
	history := []float64{35.0, 35.4, 34.8, 35.2, 35.1, 34.9, 35.3, 35.0}
	var points []MetricPoint
	for i, qty := range history {
		points = append(points, MetricPoint{MetricName: metric, Units: "degC", Date: suspectFixtureDay(i) + " 04:00:00 +0100", Qty: qty, Source: watch})
	}
	cluster := suspectFixtureDay(len(history))
	points = append(points,
		MetricPoint{MetricName: metric, Units: "degC", Date: cluster + " 03:00:00 +0100", Qty: 38.0, Source: watch},
		MetricPoint{MetricName: metric, Units: "degC", Date: cluster + " 04:00:00 +0100", Qty: 38.1, Source: watch},
	)
	insertSuspectFixture(t, db, points)

	// The fixture is meaningful only if the former rule kept the cluster.
	mean, sd := meanSD(append(append([]float64(nil), history...), 38.0, 38.1))
	if z := math.Abs(38.0-mean) / sd; z > SuspectSigma {
		t.Fatalf("former baseline z = %.2f, fixture must stay under %.0f", z, SuspectSigma)
	}

	flagged, err := db.MarkSuspectPointsAsOf(cluster, SuspectSweepDays, SuspectSigma)
	if err != nil {
		t.Fatal(err)
	}
	if flagged[metric] != 2 {
		t.Fatalf("flagged %v, want both cluster points", flagged)
	}
	for _, clock := range []string{"03:00:00", "04:00:00"} {
		if q := suspectQuality(t, db, metric, cluster+" "+clock+" +0100", watch); q != "suspect" {
			t.Fatalf("cluster point %s quality = %q, want suspect", clock, q)
		}
	}
	for i := range history {
		if q := suspectQuality(t, db, metric, suspectFixtureDay(i)+" 04:00:00 +0100", watch); q != "ok" {
			t.Fatalf("history day %d quality = %q, want ok", i, q)
		}
	}
}

// Each point is judged against its own source. A ring that reads higher than
// the watch is not an outlier for the watch baseline (or the reverse), an
// outlier within the ring is flagged although the mixed baseline would have
// hidden it, and a source with too few baseline dates is never flagged.
func TestSuspectBaselineIsPerSource(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const metric = "heart_rate_variability"
	const watch, ring, fresh = "Apple Watch", "RingConn", "New Strap"
	var points []MetricPoint
	var mixed []float64
	for d := 0; d < 12; d++ {
		w := 35 + float64(d%3)
		r := 60 + float64(d%3)
		mixed = append(mixed, w, r)
		points = append(points,
			MetricPoint{MetricName: metric, Units: "ms", Date: suspectFixtureDay(d) + " 03:00:00 +0100", Qty: w, Source: watch},
			MetricPoint{MetricName: metric, Units: "ms", Date: suspectFixtureDay(d) + " 03:00:00 +0100", Qty: r, Source: ring},
		)
	}
	for d := 9; d < 12; d++ {
		points = append(points, MetricPoint{MetricName: metric, Units: "ms", Date: suspectFixtureDay(d) + " 05:00:00 +0100", Qty: 40, Source: fresh})
	}
	day := suspectFixtureDay(12)
	at := day + " 03:00:00 +0100"
	points = append(points,
		MetricPoint{MetricName: metric, Units: "ms", Date: at, Qty: 36, Source: watch},
		MetricPoint{MetricName: metric, Units: "ms", Date: at, Qty: 75, Source: ring},
		MetricPoint{MetricName: metric, Units: "ms", Date: day + " 05:00:00 +0100", Qty: 90, Source: fresh},
	)
	insertSuspectFixture(t, db, points)

	mean, sd := meanSD(mixed)
	if z := math.Abs(75-mean) / sd; z > SuspectSigma {
		t.Fatalf("mixed-source z = %.2f, fixture must stay under %.0f", z, SuspectSigma)
	}

	if _, err := db.MarkSuspectPointsAsOf(day, SuspectSweepDays, SuspectSigma); err != nil {
		t.Fatal(err)
	}
	if q := suspectQuality(t, db, metric, at, ring); q != "suspect" {
		t.Fatalf("ring outlier quality = %q, want suspect", q)
	}
	if q := suspectQuality(t, db, metric, at, watch); q != "ok" {
		t.Fatalf("watch point quality = %q, want ok", q)
	}
	if q := suspectQuality(t, db, metric, day+" 05:00:00 +0100", fresh); q != "ok" {
		t.Fatalf("new source with 3 baseline dates quality = %q, want ok", q)
	}
	var bad int
	if err := db.pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM metric_points WHERE quality<>'ok'`).Scan(&bad); err != nil {
		t.Fatal(err)
	}
	if bad != 1 {
		t.Fatalf("%d points flagged, want only the ring outlier", bad)
	}
}

// Consecutive nightly runs flag exactly what one replay of the same range
// flags: verdicts depend only on earlier dates, evaluated in ascending order.
func TestSuspectSequentialNightlyRunsEqualReplay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const metric = "resting_heart_rate"
	sources := []string{"Apple Watch", "RingConn"}
	rng := rand.New(rand.NewSource(42))
	var points []MetricPoint
	const days = 70
	for d := 0; d < days; d++ {
		for si, source := range sources {
			base := 52 + 6*float64(si)
			for h := 0; h < 3; h++ {
				qty := base + rng.NormFloat64()*1.5
				// Outliers of mixed size, some on consecutive dates, so a
				// flag on one date changes the next date's baseline.
				if rng.Float64() < 0.04 {
					qty = base + 6 + rng.Float64()*10
				}
				points = append(points, MetricPoint{MetricName: metric, Units: "count/min",
					Date: fmt.Sprintf("%s 0%d:00:00 +0100", suspectFixtureDay(d), h+2), Qty: math.Round(qty*10) / 10, Source: source})
			}
		}
	}
	insertSuspectFixture(t, db, points)

	suspects := func() []int64 {
		t.Helper()
		rows, err := db.pool.Query(ctx, `SELECT id FROM metric_points WHERE quality='suspect' ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		return ids
	}

	first, last := 35, days-1
	for r := first; r <= last; r++ {
		if _, err := db.MarkSuspectPointsAsOf(suspectFixtureDay(r), SuspectSweepDays, SuspectSigma); err != nil {
			t.Fatalf("nightly run %s: %v", suspectFixtureDay(r), err)
		}
	}
	sequential := suspects()
	if len(sequential) < 3 {
		t.Fatalf("fixture flagged only %d points; it must exercise the ordering", len(sequential))
	}

	if _, err := db.pool.Exec(ctx, `UPDATE metric_points SET quality='ok' WHERE quality='suspect'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReplaySuspectPoints(suspectFixtureDay(first-SuspectSweepDays), suspectFixtureDay(last), SuspectSigma); err != nil {
		t.Fatal(err)
	}
	if replay := suspects(); !slices.Equal(sequential, replay) {
		t.Fatalf("replay flagged %v, sequential nightly runs flagged %v", replay, sequential)
	}

	// The re-evaluation replay on a temporary copy agrees as well.
	report, err := db.ReevaluateSuspectFlags(ctx, SuspectReevalOptions{
		From: suspectFixtureDay(first - SuspectSweepDays), To: suspectFixtureDay(last), Metrics: []string{metric},
	})
	if err != nil {
		t.Fatal(err)
	}
	if m := report.Metrics[0]; m.Flagged != 0 || m.Unflagged != 0 {
		t.Fatalf("re-evaluation of a replayed range changes %d/%d flags, want none", m.Flagged, m.Unflagged)
	}
}

// body_mass and vo2_max are no longer swept.
func TestSuspectSweepSkipsBodyMassAndVO2Max(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	var points []MetricPoint
	for d := 0; d < 12; d++ {
		points = append(points,
			MetricPoint{MetricName: "body_mass", Units: "kg", Date: suspectFixtureDay(d) + " 08:00:00 +0100", Qty: 80 + 0.1*float64(d%2), Source: "Scale"},
			MetricPoint{MetricName: "vo2_max", Units: "ml/(kg·min)", Date: suspectFixtureDay(d) + " 08:00:00 +0100", Qty: 45 + 0.1*float64(d%2), Source: "Apple Watch"},
		)
	}
	day := suspectFixtureDay(12)
	points = append(points,
		MetricPoint{MetricName: "body_mass", Units: "kg", Date: day + " 08:00:00 +0100", Qty: 76, Source: "Scale"},
		MetricPoint{MetricName: "vo2_max", Units: "ml/(kg·min)", Date: day + " 08:00:00 +0100", Qty: 49, Source: "Apple Watch"},
	)
	insertSuspectFixture(t, db, points)
	flagged, err := db.MarkSuspectPointsAsOf(day, SuspectSweepDays, SuspectSigma)
	if err != nil {
		t.Fatal(err)
	}
	if len(flagged) != 0 {
		t.Fatalf("sweep flagged %v, want nothing for body_mass and vo2_max", flagged)
	}
}

// The re-evaluation command: a dry run writes nothing; apply rewrites the
// flags to the replay result, journals each changed point and marks its date
// dirty; revert restores the journalled quality.
func TestSuspectReevaluationDryRunApplyRevert(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const hrv, watch = "heart_rate_variability", "Apple Watch"
	var points []MetricPoint
	for d := 0; d < 12; d++ {
		for h, qty := range []float64{34, 36, 38} {
			points = append(points, MetricPoint{MetricName: hrv, Units: "ms",
				Date: fmt.Sprintf("%s 0%d:00:00 +0100", suspectFixtureDay(d), h+2), Qty: qty + float64(d%2), Source: watch})
		}
		points = append(points, MetricPoint{MetricName: "body_mass", Units: "kg", Date: suspectFixtureDay(d) + " 08:00:00 +0100", Qty: 80, Source: "Scale"})
	}
	day := suspectFixtureDay(12)
	points = append(points,
		MetricPoint{MetricName: hrv, Units: "ms", Date: day + " 02:00:00 +0100", Qty: 37, Source: watch},  // wrongly flagged by the former rule
		MetricPoint{MetricName: hrv, Units: "ms", Date: day + " 03:00:00 +0100", Qty: 140, Source: watch}, // missed by the former rule
		MetricPoint{MetricName: hrv, Units: "ms", Date: day + " 04:00:00 +0100", Qty: 145, Source: watch}, // correctly flagged
		MetricPoint{MetricName: "body_mass", Units: "kg", Date: day + " 08:00:00 +0100", Qty: 77, Source: "Scale"},
	)
	insertSuspectFixture(t, db, points)
	// The flags the former rule left behind.
	for _, key := range []struct{ metric, date string }{
		{hrv, day + " 02:00:00 +0100"}, {hrv, day + " 04:00:00 +0100"}, {"body_mass", day + " 08:00:00 +0100"},
	} {
		if _, err := db.pool.Exec(ctx, `UPDATE metric_points SET quality='suspect' WHERE metric_name=$1 AND date=$2`, key.metric, key.date); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := func() map[string]string {
		t.Helper()
		rows, err := db.pool.Query(ctx, `SELECT metric_name||' '||date, quality FROM metric_points`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var k, q string
			if err := rows.Scan(&k, &q); err != nil {
				t.Fatal(err)
			}
			out[k] = q
		}
		return out
	}
	before := snapshot()
	opts := SuspectReevalOptions{From: suspectFixtureDay(0), To: day}

	dry, err := db.ReevaluateSuspectFlags(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("dry run on fixture:\n%s", FormatSuspectReevalReport(dry))
	byMetric := map[string]*SuspectReevalMetric{}
	for _, m := range dry.Metrics {
		byMetric[m.Metric] = m
	}
	if m := byMetric[hrv]; m == nil || m.Unflagged != 1 || m.Flagged != 1 || m.SuspectBefore != 2 {
		t.Fatalf("HRV dry run = %+v, want one flag cleared and one added of two", m)
	}
	if m := byMetric["body_mass"]; m == nil || !m.Retired || m.Unflagged != 1 || m.Flagged != 0 {
		t.Fatalf("body_mass dry run = %+v, want its one flag cleared", m)
	}
	if after := snapshot(); !mapsEqual(before, after) {
		t.Fatal("dry run changed metric_points")
	}

	state0, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	opts.Apply, opts.JournalTable, opts.RunID = true, "suspect_reeval_journal", "run-1"
	applied, err := db.ReevaluateSuspectFlags(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("apply on fixture:\n%s", FormatSuspectReevalReport(applied))
	want := map[string]string{
		hrv + " " + day + " 02:00:00 +0100":    "ok",
		hrv + " " + day + " 03:00:00 +0100":    "suspect",
		hrv + " " + day + " 04:00:00 +0100":    "suspect",
		"body_mass " + day + " 08:00:00 +0100": "ok",
	}
	after := snapshot()
	for k, q := range want {
		if after[k] != q {
			t.Fatalf("after apply %s = %q, want %q", k, after[k], q)
		}
	}
	var journalled int
	if err := db.pool.QueryRow(ctx, `SELECT COUNT(*) FROM suspect_reeval_journal WHERE run_id='run-1'`).Scan(&journalled); err != nil {
		t.Fatal(err)
	}
	if journalled != 3 {
		t.Fatalf("journal holds %d rows, want 3", journalled)
	}
	state1, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state1.Dirty[day] <= state0.Generation {
		t.Fatalf("date %s not marked dirty by apply (dirty=%v, generation before %d)", day, state1.Dirty, state0.Generation)
	}

	// A second apply finds nothing left to change.
	opts.RunID = "run-2"
	again, err := db.ReevaluateSuspectFlags(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range again.Metrics {
		if m.Applied != 0 {
			t.Fatalf("second apply changed %d %s points", m.Applied, m.Metric)
		}
	}
	// A used run id is refused before anything is written.
	opts.RunID = "run-1"
	if _, err := db.ReevaluateSuspectFlags(ctx, opts); err == nil {
		t.Fatal("apply reused run id run-1")
	}
	// Revert takes no range or metric, and refuses before any write.
	if _, err := db.ReevaluateSuspectFlags(ctx, SuspectReevalOptions{RevertRun: "run-1", JournalTable: "suspect_reeval_journal", Metrics: []string{hrv}}); err == nil {
		t.Fatal("revert accepted --metric")
	}
	if _, err := db.ReevaluateSuspectFlags(ctx, SuspectReevalOptions{RevertRun: "run-1", JournalTable: "suspect_reeval_journal", From: day}); err == nil {
		t.Fatal("revert accepted --from")
	}
	if after := snapshot(); after[hrv+" "+day+" 03:00:00 +0100"] != "suspect" {
		t.Fatal("a refused revert changed metric_points")
	}

	reverted, err := db.ReevaluateSuspectFlags(ctx, SuspectReevalOptions{RevertRun: "run-1", JournalTable: "suspect_reeval_journal"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("revert on fixture:\n%s", FormatSuspectReevalReport(reverted))
	if after := snapshot(); !mapsEqual(before, after) {
		t.Fatal("revert did not restore the former flags")
	}
	var pending int
	if err := db.pool.QueryRow(ctx, `SELECT COUNT(*) FROM suspect_reeval_journal WHERE run_id='run-1' AND reverted_at IS NULL`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("%d journal rows still pending after a clean revert", pending)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// A point that arrives late for an earlier date changes the baseline of later
// dates; the next nightly run re-evaluates its window in both directions and
// converges to the replay of the final data.
func TestSuspectNightlySweepConvergesAfterLateArrival(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const metric, watch = "resting_heart_rate", "Apple Watch"
	var points []MetricPoint
	for d, qty := range []float64{59, 60, 61, 59, 60, 61, 60, 70} {
		points = append(points, MetricPoint{MetricName: metric, Units: "count/min", Date: suspectFixtureDay(d) + " 04:00:00 +0100", Qty: qty, Source: watch})
	}
	insertSuspectFixture(t, db, points)
	late := suspectFixtureDay(7) + " 04:00:00 +0100"

	if _, err := db.MarkSuspectPointsAsOf(suspectFixtureDay(7), SuspectSweepDays, SuspectSigma); err != nil {
		t.Fatal(err)
	}
	if q := suspectQuality(t, db, metric, late, watch); q != "suspect" {
		t.Fatalf("70 against 59–61 = %q, want suspect", q)
	}

	// A late 80 on day one widens day eight's baseline.
	id := insertTestRawRecord(t, db, "late-arrival")
	if _, _, err := db.InsertAcceptedPointsWithDates(id, []MetricPoint{
		{MetricName: metric, Units: "count/min", Date: suspectFixtureDay(0) + " 05:00:00 +0100", Qty: 80, Source: watch},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MarkSuspectPointsAsOf(suspectFixtureDay(8), SuspectSweepDays, SuspectSigma); err != nil {
		t.Fatal(err)
	}
	if q := suspectQuality(t, db, metric, late, watch); q != "ok" {
		t.Fatalf("after the late 80 and the next nightly run, 70 = %q, want ok", q)
	}
	sequential := suspectIDs(t, db)

	if _, err := db.pool.Exec(ctx, `UPDATE metric_points SET quality='ok' WHERE quality='suspect'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReplaySuspectPoints(suspectFixtureDay(0), suspectFixtureDay(8), SuspectSigma); err != nil {
		t.Fatal(err)
	}
	if replay := suspectIDs(t, db); !slices.Equal(sequential, replay) {
		t.Fatalf("replay flagged %v, nightly runs %v", replay, sequential)
	}
}

func suspectIDs(t *testing.T, db *DB) []int64 {
	t.Helper()
	rows, err := db.pool.Query(context.Background(), `SELECT id FROM metric_points WHERE quality='suspect' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// Rows without a quantity neither count as baseline dates nor get judged.
func TestSuspectBaselineIgnoresNullQuantities(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const metric, watch = "respiratory_rate", "Apple Watch"
	insertSuspectFixture(t, db, []MetricPoint{
		{MetricName: metric, Units: "count/min", Date: suspectFixtureDay(0) + " 04:00:00 +0100", Qty: 14, Source: watch},
		{MetricName: metric, Units: "count/min", Date: suspectFixtureDay(1) + " 04:00:00 +0100", Qty: 14.2, Source: watch},
	})
	id := insertTestRawRecord(t, db, "null-qty")
	for d := 2; d < 7; d++ {
		if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source)
			VALUES ($1, $2, 'count/min', $3, NULL, $4)`, id, metric, suspectFixtureDay(d)+" 04:00:00 +0100", watch); err != nil {
			t.Fatal(err)
		}
	}
	day := suspectFixtureDay(7)
	insertSuspectFixture(t, db, []MetricPoint{{MetricName: metric, Units: "count/min", Date: day + " 04:00:00 +0100", Qty: 25, Source: watch}})
	flagged, err := db.MarkSuspectPointsAsOf(day, SuspectSweepDays, SuspectSigma)
	if err != nil {
		t.Fatal(err)
	}
	if len(flagged) != 0 {
		t.Fatalf("flagged %v with 2 real baseline dates and 5 null-only dates, want nothing", flagged)
	}
}

// Revert restores a point only while it is exactly as the run left it: a
// reading corrected in place after the apply is left alone and reported.
func TestSuspectReevalRevertSkipsCorrectedReading(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const metric, watch = "heart_rate_variability", "Apple Watch"
	var points []MetricPoint
	for d := 0; d < 10; d++ {
		points = append(points, MetricPoint{MetricName: metric, Units: "ms", Date: suspectFixtureDay(d) + " 03:00:00 +0100", Qty: 35 + float64(d%3), Source: watch})
	}
	day := suspectFixtureDay(10)
	corrected := day + " 03:00:00 +0100"
	untouched := day + " 04:00:00 +0100"
	points = append(points,
		MetricPoint{MetricName: metric, Units: "ms", Date: corrected, Qty: 150, Source: watch},
		MetricPoint{MetricName: metric, Units: "ms", Date: untouched, Qty: 160, Source: watch},
	)
	insertSuspectFixture(t, db, points)
	const journal = "suspect_reeval_journal"
	if _, err := db.ReevaluateSuspectFlags(ctx, SuspectReevalOptions{From: suspectFixtureDay(0), To: day,
		Metrics: []string{metric}, Apply: true, JournalTable: journal, RunID: "run-c"}); err != nil {
		t.Fatal(err)
	}
	if suspectQuality(t, db, metric, corrected, watch) != "suspect" || suspectQuality(t, db, metric, untouched, watch) != "suspect" {
		t.Fatal("apply did not flag both outliers")
	}
	// A later sync corrects the reading in place: same id, same quality.
	if _, err := db.pool.Exec(ctx, `UPDATE metric_points SET qty=36 WHERE metric_name=$1 AND date=$2`, metric, corrected); err != nil {
		t.Fatal(err)
	}
	report, err := db.ReevaluateSuspectFlags(ctx, SuspectReevalOptions{RevertRun: "run-c", JournalTable: journal})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("revert after an in-place correction:\n%s", FormatSuspectReevalReport(report))
	if m := report.Metrics[0]; m.Applied != 1 || m.Conflicts != 1 || m.Deleted != 0 {
		t.Fatalf("revert report = %+v, want 1 restored and 1 conflict", m)
	}
	if q := suspectQuality(t, db, metric, untouched, watch); q != "ok" {
		t.Fatalf("unchanged point after revert = %q, want ok", q)
	}
	var q string
	var qty float64
	if err := db.pool.QueryRow(ctx, `SELECT quality, qty FROM metric_points WHERE metric_name=$1 AND date=$2`, metric, corrected).Scan(&q, &qty); err != nil {
		t.Fatal(err)
	}
	if q != "suspect" || qty != 36 {
		t.Fatalf("corrected point after revert = %s %.1f, want it untouched (suspect 36)", q, qty)
	}
	var reverted, pending int
	if err := db.pool.QueryRow(ctx, `SELECT COUNT(*) FILTER (WHERE reverted_at IS NOT NULL), COUNT(*) FILTER (WHERE reverted_at IS NULL)
		FROM suspect_reeval_journal WHERE run_id='run-c'`).Scan(&reverted, &pending); err != nil {
		t.Fatal(err)
	}
	if reverted != 1 || pending != 1 {
		t.Fatalf("journal reverted=%d pending=%d, want 1 and 1", reverted, pending)
	}
}

// Withdrawing a date's only sample clears the cached daily value, so the
// rebuild leaves it empty instead of keeping the withdrawn reading; revert
// brings it back.
func TestSuspectReevalApplyClearsStaleDailyValue(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const metric, watch = "resting_heart_rate", "Apple Watch"
	var points []MetricPoint
	for d := 0; d < 10; d++ {
		points = append(points, MetricPoint{MetricName: metric, Units: "count/min", Date: suspectFixtureDay(d) + " 04:00:00 +0100", Qty: 55 + float64(d%3), Source: watch})
	}
	day := suspectFixtureDay(10)
	points = append(points, MetricPoint{MetricName: metric, Units: "count/min", Date: day + " 04:00:00 +0100", Qty: 90, Source: watch})
	insertSuspectFixture(t, db, points)
	rhr := func() *float64 {
		t.Helper()
		var v *float64
		if err := db.pool.QueryRow(ctx, `SELECT rhr_avg FROM daily_scores WHERE date=$1`, day).Scan(&v); err != nil {
			t.Fatalf("read daily rhr: %v", err)
		}
		return v
	}
	if err := db.UpsertRecentCache([]string{day}, true); err != nil {
		t.Fatal(err)
	}
	if v := rhr(); v == nil || *v != 90 {
		t.Fatalf("seeded rhr_avg = %v, want 90", v)
	}

	const journal = "suspect_reeval_journal"
	if _, err := db.ReevaluateSuspectFlags(ctx, SuspectReevalOptions{From: suspectFixtureDay(0), To: day,
		Metrics: []string{metric}, Apply: true, JournalTable: journal, RunID: "run-d"}); err != nil {
		t.Fatal(err)
	}
	// The recovery pass rebuilds the dirty date from the remaining ok points;
	// with none left it reports that there is no hourly data.
	if err := db.UpsertRecentCache([]string{day}, true); err != nil && !errors.Is(err, ErrNoHourlyMetricData) {
		t.Fatal(err)
	}
	if v := rhr(); v != nil {
		t.Fatalf("rhr_avg after withdrawing the only sample = %v, want empty", *v)
	}

	if _, err := db.ReevaluateSuspectFlags(ctx, SuspectReevalOptions{RevertRun: "run-d", JournalTable: journal}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertRecentCache([]string{day}, true); err != nil {
		t.Fatal(err)
	}
	if v := rhr(); v == nil || *v != 90 {
		t.Fatalf("rhr_avg after revert = %v, want 90", v)
	}
}
