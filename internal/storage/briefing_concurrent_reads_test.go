package storage

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// On a pool the briefing reads its independent parts (aux and illness lanes,
// the illness load dates) side by side; inside a transaction the same parts
// run one after another in their original order. Both must give the same
// response, and the pool path records its stages.
func TestHealthBriefingConcurrentReadsMatchSequential(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	day := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)
	date := func(back int) string { return day.AddDate(0, 0, -back).Format(time.DateOnly) }
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores(date,hrv_avg,rhr_avg,sleep_total,sleep_core,sleep_deep,sleep_rem,sleep_awake,steps,calories,resp_avg,spo2_avg)
		SELECT ($1::date-n)::text,48+n%5,58+n%3,7.2+(n%4)*0.2,4,1,1.6,0.3,6000+n*37,450+n,15.5+(n%3)*0.2,96.5
		FROM generate_series(0,40) n`, date(0)); err != nil {
		t.Fatal(err)
	}
	id, err := db.InsertRaw(Record{ContentType: "application/json", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	var points []MetricPoint
	for back := 0; back <= 35; back++ {
		for hour := 0; hour < 24; hour++ {
			stamp := fmt.Sprintf("%s %02d:%02d:00 +0000", date(back), hour, 7+back%20)
			hr := 55.0 + float64(hour%7) + float64(back%5)
			if hour >= 8 && hour <= 21 {
				hr += 18
			}
			points = append(points, MetricPoint{MetricName: "heart_rate", Units: "count/min", Date: stamp, Qty: hr, Source: "Watch"})
			if hour < 6 {
				points = append(points,
					MetricPoint{MetricName: "respiratory_rate", Units: "count/min", Date: stamp, Qty: 15 + float64(back%3)*0.3, Source: "Watch"},
					MetricPoint{MetricName: "heart_rate_variability", Units: "ms", Date: stamp, Qty: 45 + float64((back+hour)%9), Source: "Watch"})
			}
		}
		points = append(points,
			MetricPoint{MetricName: "sleep_core", Units: "hr", Date: date(back) + " 01:10:00 +0000", Qty: 4.2, Source: "Watch"},
			MetricPoint{MetricName: "sleep_deep", Units: "hr", Date: date(back) + " 00:05:00 +0000", Qty: 1, Source: "Watch"},
			MetricPoint{MetricName: "sleep_rem", Units: "hr", Date: date(back) + " 05:30:00 +0000", Qty: 1.5, Source: "Watch"},
			MetricPoint{MetricName: "step_count", Units: "count", Date: date(back) + " 12:00:00 +0000", Qty: 5000, Source: "Watch"})
	}
	if err := db.InsertPoints(id, points); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,min_val,max_val,sample_count)
		SELECT metric_name, SUBSTRING(date,1,13)||':00', source, AVG(qty), MIN(qty), MAX(qty), COUNT(*)
		FROM metric_points GROUP BY 1,2,3 ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}

	timings := &StageTimings{}
	if _, err := db.GetHealthBriefingContext(WithStageTimings(ctx, timings), "en"); err != nil {
		t.Fatal(err)
	}
	// Latest values are attached on the request's pool handle in both paths
	// (and start a background save), so the comparison stops before them.
	concurrent, err := db.healthBriefingWithoutLatest(ctx, "en")
	if err != nil {
		t.Fatal(err)
	}
	if !db.concurrentReads() {
		t.Fatal("the test pool must take the concurrent path")
	}
	tx, err := db.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	if unit.concurrentReads() {
		t.Fatal("the transaction unit must take the sequential path")
	}
	sequential, err := unit.healthBriefingWithoutLatest(ctx, "en")
	if err != nil {
		t.Fatal(err)
	}
	if concurrent.Date != date(0) || concurrent.IllnessSuspicion == nil {
		t.Fatalf("fixture did not reach the illness classification: date=%q illness=%v", concurrent.Date, concurrent.IllnessSuspicion)
	}
	got, _ := json.Marshal(concurrent)
	want, _ := json.Marshal(sequential)
	if string(got) != string(want) {
		t.Fatalf("concurrent briefing differs from the sequential one:\nconcurrent: %s\nsequential: %s", got, want)
	}
	recorded := map[string]bool{}
	for _, e := range timings.Entries() {
		recorded[e.Name] = true
	}
	for _, stage := range []string{"latest_date", "daily_window", "energy_load", "sri", "checkin", "illness", "compute_briefing", "daily_decision", "latest_values"} {
		if !recorded[stage] {
			t.Errorf("stage %s not recorded: %+v", stage, timings.Entries())
		}
	}
}
