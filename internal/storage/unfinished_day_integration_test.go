package storage

import (
	"testing"
	"time"
)

// summarize_metric counts today's running total of a SUM metric in no average or
// minimum; a maximum reached today counts.
func TestSummarizeMetricLeavesOutUnfinishedDay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	raw, err := db.InsertRaw(Record{Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	today, err := time.Parse(time.DateOnly, db.Today())
	if err != nil {
		t.Fatal(err)
	}
	insert := func(daysAgo int, qty float64) {
		t.Helper()
		at := today.AddDate(0, 0, -daysAgo).Format(time.DateOnly) + " 00:30:00 +0000"
		if err := db.InsertPoints(raw, []MetricPoint{{MetricName: "step_count", Units: "count", Source: "Apple Watch", Date: at, Qty: qty}}); err != nil {
			t.Fatal(err)
		}
	}
	insert(3, 9000)
	insert(2, 4000)
	insert(1, 6000)
	insert(0, 100)
	if err := db.BackfillAggregates(false); err != nil {
		t.Fatal(err)
	}
	stats, err := db.SummarizeMetric("step_count", 2)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Count != 2 || stats.Avg != 5000 || stats.Min != 4000 || stats.Max != 6000 || len(stats.Daily) != 3 {
		t.Fatalf("stats: %+v", stats)
	}
	insert(0, 20000)
	if err := db.BackfillAggregates(false); err != nil {
		t.Fatal(err)
	}
	if stats, err = db.SummarizeMetric("step_count", 2); err != nil || stats.Avg != 5000 || stats.Min != 4000 || stats.Max <= 6000 {
		t.Fatalf("a maximum of today: %+v %v", stats, err)
	}
}
