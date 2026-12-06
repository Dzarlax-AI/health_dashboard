package storage

import (
	"math"
	"testing"
	"time"
)

func seedSignedPoints(t *testing.T, db *DB, points ...MetricPoint) {
	t.Helper()
	if err := db.InsertPoints(insertTestRawRecord(t, db, "signed-fixture"), points); err != nil {
		t.Fatal(err)
	}
	for _, day := range []string{"2026-03-01", "2026-03-02"} {
		if err := db.upsertHourlyAvgForDate(day); err != nil {
			t.Fatal(err)
		}
		if err := db.upsertDailyForDate(day); err != nil {
			t.Fatal(err)
		}
	}
}

func TestZeroAndSignedHealthKitKeysAreReadFromMetricPoints(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedSignedPoints(t, db,
		MetricPoint{MetricName: "mood_valence", Units: "valence", Date: "2026-03-01 08:00:00 +0100", Qty: -0.6, Source: "Health"},
		MetricPoint{MetricName: "mood_valence", Units: "valence", Date: "2026-03-01 20:00:00 +0100", Qty: -0.2, Source: "Health"},
		MetricPoint{MetricName: "mood_valence_daily", Units: "valence", Date: "2026-03-02 00:00:00 +0100", Qty: -0.4, Source: "Health"},
		MetricPoint{MetricName: "symptom_headache", Units: "ordinal", Date: "2026-03-01 09:00:00 +0100", Qty: 0, Source: "Health"},
		MetricPoint{MetricName: "ovulation_test_result", Units: "ordinal", Date: "2026-03-02 07:00:00 +0100", Qty: 0, Source: "Test App"},
		MetricPoint{MetricName: "symptom_fatigue", Units: "ordinal", Date: "2026-03-01 10:00:00 +0100", Qty: 2, Source: "Health"},
		MetricPoint{MetricName: "heart_rate", Units: "count/min", Date: "2026-03-01 08:00:00 +0100", Qty: 60, Source: "Watch"},
	)
	// The caches drop non-positive values, which is why these keys bypass them.
	var cached int
	if err := db.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM hourly_metrics WHERE metric_name IN ('mood_valence','symptom_headache','ovulation_test_result')`).Scan(&cached); err != nil || cached != 0 {
		t.Fatalf("cache rows for non-positive observations = %d, %v", cached, err)
	}

	for _, bucket := range []string{"minute", "hour", "day"} {
		got, err := db.GetMetricData("mood_valence", "2026-03-01", "2026-03-02 23:59:59", bucket, "AVG")
		if err != nil || len(got) == 0 {
			t.Fatalf("mood %s = %v, %v", bucket, got, err)
		}
		for _, p := range got {
			if p.Qty >= 0 {
				t.Fatalf("mood %s lost its sign: %+v", bucket, got)
			}
		}
	}
	day, _ := db.GetMetricData("mood_valence", "2026-03-01", "2026-03-02 23:59:59", "day", "AVG")
	if len(day) != 1 || math.Abs(day[0].Qty-(-0.4)) > 1e-6 || day[0].Min != -0.6 || day[0].Max != -0.2 {
		t.Fatalf("all-negative mood day = %+v", day)
	}
	zero, err := db.GetMetricData("symptom_headache", "2026-03-01", "2026-03-01 23:59:59", "day", "AVG")
	if err != nil || len(zero) != 1 || zero[0].Qty != 0 {
		t.Fatalf("absent symptom = %+v, %v", zero, err)
	}
	negative, err := db.GetMetricData("ovulation_test_result", "2026-03-02", "2026-03-02 23:59:59", "hour", "AVG")
	if err != nil || len(negative) != 1 || negative[0].Qty != 0 {
		t.Fatalf("negative ovulation test = %+v, %v", negative, err)
	}

	bySource, err := db.GetMetricDataBySource("mood_valence", "2026-03-01", "2026-03-02 23:59:59", "day", "AVG")
	if err != nil || len(bySource) != 1 || bySource[0].Source != "Health" || len(bySource[0].Points) != 1 || bySource[0].Points[0].Qty >= 0 {
		t.Fatalf("mood by source = %+v, %v", bySource, err)
	}
	viaContract, err := db.MetricDataForContract("symptom_headache", "2026-03-01", "2026-03-01 23:59:59", "day", "AVG", false)
	if err != nil || len(viaContract) != 1 || viaContract[0].Qty != 0 {
		t.Fatalf("contract read = %+v, %v", viaContract, err)
	}

	latest, err := db.GetLatestMetricValues()
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]LatestValue{}
	for _, v := range latest {
		values[v.Metric] = v
	}
	if v := values["mood_valence"]; v.Date != "2026-03-01" || math.Abs(v.Value-(-0.4)) > 1e-6 || v.Unit != "valence" {
		t.Fatalf("latest mood = %+v", v)
	}
	if v, ok := values["symptom_headache"]; !ok || v.Value != 0 {
		t.Fatalf("latest absent symptom = %+v, %v", v, ok)
	}
	if _, ok := values["heart_rate"]; !ok {
		t.Fatal("existing metrics disappeared from the latest values")
	}

	metrics, err := db.ListMetrics()
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, m := range metrics {
		counts[m.Name] = m.Count
	}
	if counts["mood_valence"] != 2 || counts["symptom_headache"] != 1 || counts["heart_rate"] == 0 {
		t.Fatalf("metric list counts = %v", counts)
	}
	if min, max, err := db.GetMetricDateRange("symptom_headache"); err != nil || min != "2026-03-01" || max != "2026-03-01" {
		t.Fatalf("date range = %q %q %v", min, max, err)
	}
}

func TestExistingMetricsStillReadFromTheCache(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedSignedPoints(t, db,
		MetricPoint{MetricName: "heart_rate", Units: "count/min", Date: "2026-03-01 08:00:00 +0100", Qty: 60, Source: "Watch"},
		MetricPoint{MetricName: "heart_rate", Units: "count/min", Date: "2026-03-01 08:30:00 +0100", Qty: 0, Source: "Watch"},
	)
	if usesSignedRawReads("heart_rate") || usesSignedRawReads("step_count") || usesSignedRawReads("high_heart_rate_event") {
		t.Fatal("only ordinal and valence keys bypass the caches")
	}
	got, err := db.GetMetricData("heart_rate", "2026-03-01", "2026-03-01 23:59:59", "hour", "AVG")
	if err != nil || len(got) != 1 || got[0].Qty != 60 {
		t.Fatalf("heart_rate hour = %+v, %v (a zero reading stays excluded)", got, err)
	}
}

func TestXMLCorrectionRemovesStaleCycleStart(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const (
		flowKey  = "menstrual_flow"
		startKey = "menstrual_cycle_start"
		day1     = "2026-02-01 08:00:00 +0100"
		day2     = "2026-02-02 08:00:00 +0100"
		day3     = "2026-02-03 08:00:00 +0100"
	)
	flow := func(date string) MetricPoint {
		return MetricPoint{MetricName: flowKey, Units: "ordinal", Date: date, Qty: 2, Source: "Cycle App"}
	}
	start := func(date string) MetricPoint {
		return MetricPoint{MetricName: startKey, Units: "count", Date: date, Qty: 1, Source: "Cycle App"}
	}
	commit := func(snapshot time.Time, points ...MetricPoint) {
		t.Helper()
		session, err := db.BeginAppleHealthXMLImport(ImportOptions{SourceName: "cycle", SnapshotAt: snapshot})
		if err != nil {
			t.Fatal(err)
		}
		if err := session.AddPoints(points); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	count := func(date string) int {
		var n int
		if err := db.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM metric_points WHERE metric_name=$1 AND date=$2`, startKey, date).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	now := time.Now()
	commit(now.Add(time.Minute), flow(day1), start(day1), flow(day2), start(day2), flow(day3))
	if count(day1) != 1 || count(day2) != 1 {
		t.Fatal("first snapshot did not store the cycle starts")
	}
	// A live cycle start received after the next snapshot must survive it.
	live := MetricPoint{MetricName: startKey, Units: "count", Date: day3, Qty: 1, Source: "Cycle App"}
	if err := db.InsertPoints(insertTestRawRecord(t, db, "live-cycle"), []MetricPoint{live}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(t.Context(), `UPDATE metric_points SET received_at = now() + interval '1 hour', source_snapshot_at = now() + interval '1 hour' WHERE metric_name=$1 AND date=$2`, startKey, day3); err != nil {
		t.Fatal(err)
	}
	// The corrected export still has the flow samples but day1 is no longer a
	// cycle start; day2 stays one.
	commit(now.Add(2*time.Minute), flow(day1), flow(day2), start(day2), flow(day3))
	if count(day1) != 0 {
		t.Fatal("the stale cycle start survived the corrected snapshot")
	}
	if count(day2) != 1 {
		t.Fatal("a cycle start the new snapshot still reports was removed")
	}
	if count(day3) != 1 {
		t.Fatal("a later live cycle start was removed by an older snapshot")
	}
	var flows int
	if err := db.pool.QueryRow(t.Context(), `SELECT COUNT(*) FROM metric_points WHERE metric_name=$1`, flowKey).Scan(&flows); err != nil || flows != 3 {
		t.Fatalf("flow rows = %d, %v", flows, err)
	}
}
