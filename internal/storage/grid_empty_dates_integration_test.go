package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestGridEmptyDatesMatchThePerDatePath rebuilds a history that is mostly
// without sleep, heart rate and HRV (steps and weight only, as before the first
// watch) with the shared window read and the reuse of equal evaluations, and
// without them. Every grid row must be the same.
func TestGridEmptyDatesMatchThePerDatePath(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	defer func() { gridPointsBatchDisabled, gridEvalMemoDisabled = false, false }()
	ctx := context.Background()
	loc, _ := time.LoadLocation(fxTZ)
	today := time.Now().In(loc).Format(isoDate)
	from, watch := subtractDays(today, 160), subtractDays(today, 45)
	if err := db.SaveSettings(map[string]string{"timezone": fxTZ}); err != nil {
		t.Fatal(err)
	}
	seedPhaseChunkFixture(t, db, watch, subtractDays(today, 1))
	var points []MetricPoint
	for i, d := 0, from; d < watch; i, d = i+1, subtractDays(d, -1) {
		if i%5 != 3 {
			points = append(points,
				MetricPoint{MetricName: "step_count", Units: "count", Source: "iPhone", Date: d + " 09:10:00 +0100", Qty: float64(2000 + 137*(i%11))},
				MetricPoint{MetricName: "active_energy", Units: "kcal", Source: "iPhone", Date: d + " 09:10:00 +0100", Qty: float64(150+7*(i%13)) + 0.1})
		}
		if i%9 == 0 {
			points = append(points, MetricPoint{MetricName: "body_mass", Units: "kg", Source: "Scale", Date: d + " 07:00:00 +0100", Qty: 80})
		}
		// One stray reading: the dates after it hold a dated sample.
		if i == 60 {
			points = append(points, MetricPoint{MetricName: "heart_rate", Units: "count/min", Source: "Strap", Date: d + " 03:00:00 +0100", Qty: 55},
				MetricPoint{MetricName: "resting_heart_rate", Units: "bpm", Source: "Strap", Date: d + " 07:00:00 +0100", Qty: 55})
		}
	}
	insertHRVRepairPoints(t, db, points)
	// The full run below rebuilds every date: nothing is left to repair.
	dirty, err := db.CaptureCacheDirty(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteCacheDirty(ctx, dirty); err != nil {
		t.Fatal(err)
	}
	runFullMaintenance(t, db)
	analyzeV5(t, db)

	rebuild := func(perDate bool) map[string][]string {
		t.Helper()
		gridPointsBatchDisabled, gridEvalMemoDisabled = perDate, perDate
		if err := db.rebuildGridRange(ctx, from, today); err != nil {
			t.Fatal(err)
		}
		return gridRows(t, db, today)
	}
	want := rebuild(true)
	var empty int
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_daily_readiness where date < $1 and raw_score is null`, watch).Scan(&empty); err != nil || empty < 60 {
		t.Fatalf("fixture too weak: %d dates without a score, %v", empty, err)
	}
	if diff := gridRowsDiffer(want, rebuild(false)); len(diff) > 0 {
		t.Errorf("the shared path differs:\n%s", strings.Join(diff, "\n"))
	}
}

// The reuse key must tell apart inputs that differ only in where a day stands.
func TestIllnessEvidenceMemoKeyKeepsDistances(t *testing.T) {
	key := func(date, row string) string {
		return illnessEvidenceMemoKey(date, nil, []byte("[]"), []byte(fmt.Sprintf(`[{"day":%q}]`, row)), nil)
	}
	if key("2024-05-10", "2024-05-09") != key("2024-06-20", "2024-06-19") {
		t.Error("the same distance gives different keys")
	}
	if key("2024-05-10", "2024-05-09") == key("2024-05-10", "2024-05-08") {
		t.Error("different distances share a key")
	}
	if illnessEvidenceMemoKey("2024-05-10", []illnessChannelRow{{ChDates: []string{"2024-05-10"}}}, []byte("[]"), []byte("[]"), nil) != "" {
		t.Error("an input with a dated sample is shared")
	}
}
