package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/storage"
)

// TestSleepScreenComposesFromTheSameReadsAsSleepNights seeds two nights and
// checks the screen end to end: the profile flag, the reads in the current
// metrics contract, the stages-not-measured note of a coarse night, the
// hero without a norm when the comparison setting is off, and that the
// numbers equal /api/sleep/nights for the same nights.
func TestSleepScreenComposesFromTheSameReadsAsSleepNights(t *testing.T) {
	db, schema, cleanup := testTenantDB(t)
	defer cleanup()
	if _, err := sharedTenantPool.Exec(t.Context(), `ALTER TABLE metric_points ADD COLUMN IF NOT EXISTS quality TEXT NOT NULL DEFAULT 'ok'`); err != nil {
		t.Fatal(err)
	}
	id, err := db.InsertRaw(storage.Record{ContentType: "application/json", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	// Nights relative to today keep the test inside the 90-day chart range.
	today := time.Now()
	older := today.AddDate(0, 0, -3).Format(time.DateOnly)
	newest := today.AddDate(0, 0, -1).Format(time.DateOnly)
	var points []storage.MetricPoint
	add := func(source, date string, values map[string]float64) {
		for metric, qty := range values {
			points = append(points, storage.MetricPoint{MetricName: metric, Units: "hr", Date: date + " 07:00:00 +0000", Qty: qty, Source: source})
		}
	}
	add("Apple Watch Ultra", older, map[string]float64{"sleep_total": 7.5, "sleep_deep": 1.5, "sleep_rem": 1.5, "sleep_core": 4.5, "sleep_awake": 0.5})
	add("RingConn", newest, map[string]float64{"sleep_total": 6.5, "sleep_unspecified": 6.5})
	if err := db.InsertPoints(id, points); err != nil {
		t.Fatal(err)
	}
	for _, p := range points {
		if _, err := sharedTenantPool.Exec(t.Context(), `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,min_val,max_val,sample_count)
			VALUES ($1,$2,$3,$4,$4,$4,1)`, p.MetricName, p.Date[:13]+":00", p.Source, p.Qty); err != nil {
			t.Fatal(err)
		}
	}
	handler := &Handler{}
	get := func(route http.HandlerFunc, path string, out any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetPathValue("key", "sleep")
		req = req.WithContext(ctxdb.WithDB(req.Context(), db, schema))
		w := httptest.NewRecorder()
		route(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}

	var off clientapi.ScreenView
	get(handler.screen, "/api/screens/sleep?lang=ru", &off)
	if off.Enabled || len(off.Blocks) != 0 || off.Hero != nil {
		t.Fatalf("flag off: %+v", off)
	}

	if err := db.SaveSettings(map[string]string{screenSleepSetting: "true"}); err != nil {
		t.Fatal(err)
	}
	var view clientapi.ScreenView
	get(handler.screen, "/api/screens/sleep?lang=ru", &view)
	if err := view.Validate(); err != nil {
		t.Fatal(err)
	}
	if !view.Enabled || view.Date != newest || view.Lang != "ru" {
		t.Fatalf("view: %+v", view)
	}
	if view.Hero == nil || view.Hero.Ring.ValueText != "6 ч 30 мин" || view.Hero.Ring.Caption != "Время сна" ||
		view.Hero.Ring.Fraction != nil || view.Hero.Action != nil {
		t.Fatalf("hero without a norm: %+v %+v", view.Hero, view.Hero.Ring)
	}
	byID := map[string]clientapi.ScreenBlock{}
	for _, b := range view.Blocks {
		byID[b.ID] = b
	}
	structure, ok := byID["sleep.structure"]
	if !ok || structure.Breakdown.Note == "" {
		t.Fatalf("coarse night keeps the stages-not-measured note: %+v", structure)
	}
	if src, ok := byID["sleep.source"]; !ok || src.List.Rows[0].Title != "RingConn" || src.List.Rows[0].Icon != "ring" {
		t.Fatalf("source: %+v", src)
	}

	var nights clientapi.SleepNightsResponse
	get(handler.sleepNights, "/api/sleep/nights?from="+older+"&to="+newest, &nights)
	chart, ok := byID["sleep.stages_chart"]
	if !ok {
		t.Fatal("no stages chart")
	}
	points2 := map[string]clientapi.ScreenStackedPoint{}
	for _, p := range chart.ChartStacked.Points {
		points2[p.Date] = p
	}
	for _, n := range nights.Nights {
		p, ok := points2[n.Date]
		if !ok {
			t.Fatalf("chart misses night %s", n.Date)
		}
		if n.DeepHours != nil && p.Values["deep"] != *n.DeepHours {
			t.Errorf("%s deep %v, nights %v", n.Date, p.Values["deep"], *n.DeepHours)
		}
		if n.UnspecifiedHours != nil && p.Values["unspecified"] != *n.UnspecifiedHours {
			t.Errorf("%s unspecified %v, nights %v", n.Date, p.Values["unspecified"], *n.UnspecifiedHours)
		}
	}
}
