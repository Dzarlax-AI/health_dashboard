package storage

import (
	"testing"
)

func liveGuardXmin(t *testing.T, db *DB, query string, args ...any) map[string]string {
	t.Helper()
	ctx, cancel := queryCtx()
	defer cancel()
	rows, err := db.pool.Query(ctx, query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, xmin string
		if err := rows.Scan(&key, &xmin); err != nil {
			t.Fatal(err)
		}
		out[key] = xmin
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestLiveRefreshDoesNotRewriteUnchangedAggregates(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const day = "2026-07-01"
	hourlyQ := `SELECT metric_name||'|'||hour||'|'||source, xmin::text FROM hourly_metrics ORDER BY 1`
	dailyQ := `SELECT date, xmin::text FROM daily_scores WHERE date=$1`

	points := []MetricPoint{
		hrvRepairPoint(day+" 08:00:00 +0200", "Watch", 60),
		hrvRepairPoint(day+" 09:00:00 +0200", "Watch", 70),
		{MetricName: "heart_rate", Units: "count/min", Date: day + " 08:10:00 +0200", Source: "Watch", Qty: 65},
		{MetricName: "heart_rate", Units: "count/min", Date: day + " 10:10:00 +0200", Source: "Watch", Qty: 75},
		{MetricName: "active_energy", Units: "kcal", Date: day + " 11:00:00 +0200", Source: "Watch", Qty: 12},
	}
	if err := db.InsertPoints(insertTestRawRecord(t, db, "live-guard-fixture"), points); err != nil {
		t.Fatal(err)
	}
	refresh := func() {
		t.Helper()
		if _, err := db.rebuildRecentAggregateDate(t.Context(), day, liveDailySQL(false)); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	hourly1 := liveGuardXmin(t, db, hourlyQ)
	daily1 := liveGuardXmin(t, db, dailyQ, day)
	if len(hourly1) < 4 || len(daily1) != 1 {
		t.Fatalf("fixture produced hourly=%d daily=%d rows", len(hourly1), len(daily1))
	}

	refresh()
	if got := liveGuardXmin(t, db, hourlyQ); !equalStringMaps(got, hourly1) {
		t.Fatalf("unchanged hourly rows were rewritten: before=%v after=%v", hourly1, got)
	}
	if got := liveGuardXmin(t, db, dailyQ, day); !equalStringMaps(got, daily1) {
		t.Fatalf("unchanged daily row was rewritten: before=%v after=%v", daily1, got)
	}

	// Change one HRV sample: its hour and the daily row must be rewritten with
	// the new value; every other hourly row must keep its xmin.
	changed := hrvRepairPoint(day+" 09:00:00 +0200", "Watch", 90)
	if err := db.InsertPoints(insertTestRawRecord(t, db, "live-guard-change"), []MetricPoint{changed}); err != nil {
		t.Fatal(err)
	}
	refresh()
	hourly3 := liveGuardXmin(t, db, hourlyQ)
	var moved []string
	for k, v := range hourly3 {
		if hourly1[k] != v {
			moved = append(moved, k)
		}
	}
	if len(moved) == 0 {
		t.Fatal("changed hourly value was not written")
	}
	for _, k := range moved {
		if len(k) < 24 || k[:24] != "heart_rate_variability|2" {
			t.Fatalf("unrelated hourly row rewritten: %s", k)
		}
	}
	if got := liveGuardXmin(t, db, dailyQ, day); equalStringMaps(got, daily1) {
		t.Fatal("changed daily value was not written")
	}
	var avg float64
	if err := db.pool.QueryRow(t.Context(), `SELECT avg_val FROM hourly_metrics WHERE metric_name='heart_rate_variability' AND hour LIKE $1 AND avg_val>80`, day+"%").Scan(&avg); err != nil {
		t.Fatalf("new hourly value missing: %v", err)
	}
	var hrv float64
	if err := db.pool.QueryRow(t.Context(), `SELECT hrv_avg FROM daily_scores WHERE date=$1`, day).Scan(&hrv); err != nil || hrv <= 60 {
		t.Fatalf("daily hrv not updated: %v %v", hrv, err)
	}
}

func equalStringMaps(a, b map[string]string) bool {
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
