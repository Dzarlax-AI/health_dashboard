package storage

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"
)

// A same-day autonomic outlier is flagged by the ingest itself, so the day's
// hrv_avg written by the inline cache refresh excludes it at once instead of
// after the 03:00 sweep. Ordinary points of the same record stay ok, and the
// nightly sweep finds nothing left to flag.
func TestIngestFlagsSameDayOutlierBeforeCacheRefresh(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const watch = "Apple Watch"
	now := time.Now().UTC()
	at := func(day time.Time, clock string) string {
		return day.Format(time.DateOnly) + " " + clock + " +0000"
	}

	var history []MetricPoint
	for d := 20; d >= 1; d-- {
		day := now.AddDate(0, 0, -d)
		for i, qty := range []float64{30, 34, 38, 36} {
			history = append(history, MetricPoint{MetricName: "heart_rate_variability", Units: "ms",
				Date: at(day, fmt.Sprintf("0%d:15:00", i+1)), Qty: qty + float64(d%3), Source: watch})
		}
	}
	historyID := insertTestRawRecord(t, db, "hrv-history")
	if _, _, err := db.InsertAcceptedPointsWithDates(historyID, history, nil); err != nil {
		t.Fatalf("insert history: %v", err)
	}
	var flaggedHistory int
	if err := db.pool.QueryRow(ctx, `SELECT COUNT(*) FROM metric_points WHERE quality<>'ok'`).Scan(&flaggedHistory); err != nil {
		t.Fatal(err)
	}
	if flaggedHistory != 0 {
		t.Fatalf("ordinary history flagged %d points", flaggedHistory)
	}

	today := now.Format(time.DateOnly)
	id := insertTestRawRecord(t, db, "hrv-today")
	_, dates, err := db.InsertAcceptedPointsWithDates(id, []MetricPoint{
		{MetricName: "heart_rate_variability", Units: "ms", Date: at(now, "00:45:00"), Qty: 34, Source: watch},
		{MetricName: "heart_rate_variability", Units: "ms", Date: at(now, "00:46:00"), Qty: 145.5, Source: watch},
		{MetricName: "heart_rate_variability", Units: "ms", Date: at(now, "00:50:00"), Qty: 36, Source: watch},
	}, nil)
	if err != nil {
		t.Fatalf("insert today: %v", err)
	}
	quality := func(clock string) string {
		t.Helper()
		var q string
		if err := db.pool.QueryRow(ctx, `SELECT quality FROM metric_points WHERE metric_name='heart_rate_variability' AND date=$1`, at(now, clock)).Scan(&q); err != nil {
			t.Fatal(err)
		}
		return q
	}
	if got := quality("00:46:00"); got != "suspect" {
		t.Fatalf("outlier quality right after ingest = %q, want suspect", got)
	}
	if quality("00:45:00") != "ok" || quality("00:50:00") != "ok" {
		t.Fatal("ordinary points of the same record must stay ok")
	}

	if err := db.UpsertRecentCache(dates, true); err != nil {
		t.Fatalf("inline cache refresh: %v", err)
	}
	var hrv *float64
	if err := db.pool.QueryRow(ctx, `SELECT hrv_avg FROM daily_scores WHERE date=$1`, today).Scan(&hrv); err != nil {
		t.Fatalf("read today's daily row: %v", err)
	}
	if hrv == nil || math.Abs(*hrv-35) > 1e-6 {
		t.Fatalf("today's hrv_avg = %v, want 35 (the outlier excluded)", hrv)
	}

	swept, err := db.MarkSuspectPoints(SuspectSweepDays, SuspectSigma)
	if err != nil {
		t.Fatalf("nightly sweep: %v", err)
	}
	if swept["heart_rate_variability"] != 0 {
		t.Fatalf("nightly sweep flagged %d more HRV points, want none", swept["heart_rate_variability"])
	}
}
