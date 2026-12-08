package storage

import (
	"context"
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
		if m.AppliedCount != 0 {
			t.Fatalf("second apply changed %d %s points", m.AppliedCount, m.Metric)
		}
	}

	reverted, err := db.ReevaluateSuspectFlags(ctx, SuspectReevalOptions{RevertRun: "run-1", JournalTable: "suspect_reeval_journal"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("revert on fixture:\n%s", FormatSuspectReevalReport(reverted))
	if after := snapshot(); !mapsEqual(before, after) {
		t.Fatal("revert did not restore the former flags")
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
