package ui

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/storage"
)

// TestSleepNightsMatchesMetricsDataAndCanonicalEfficiency proves the one-call
// operation returns exactly the per-metric day values /api/metrics/data serves,
// applies ComputeSleepEfficiency, and that metrics/data carries a summary.
func TestSleepNightsMatchesMetricsDataAndCanonicalEfficiency(t *testing.T) {
	db, schema, cleanup := testTenantDB(t)
	defer cleanup()
	if _, err := sharedTenantPool.Exec(t.Context(), `ALTER TABLE metric_points ADD COLUMN IF NOT EXISTS quality TEXT NOT NULL DEFAULT 'ok'`); err != nil {
		t.Fatal(err)
	}
	id, err := db.InsertRaw(storage.Record{ContentType: "application/json", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	var points []storage.MetricPoint
	add := func(date string, values map[string]float64) {
		for metric, qty := range values {
			points = append(points, storage.MetricPoint{MetricName: metric, Units: "hr", Date: date + " 07:00:00 +0000", Qty: qty, Source: "Watch"})
		}
	}
	// Eligible staged night with awake time.
	add("2026-10-04", map[string]float64{"sleep_total": 7.5, "sleep_deep": 1.5, "sleep_rem": 1.5, "sleep_core": 4.5, "sleep_awake": 0.5})
	// Short night: ineligible, total out of range.
	add("2026-10-05", map[string]float64{"sleep_total": 2, "sleep_core": 2, "sleep_awake": 0.2})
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
	var nights clientapi.SleepNightsResponse
	get(handler.sleepNights, "/api/sleep/nights?from=2026-10-01&to=2026-10-05", &nights)
	if len(nights.Nights) != 2 {
		t.Fatalf("nights: %+v", nights)
	}
	good, short := nights.Nights[0], nights.Nights[1]
	if good.Date != "2026-10-04" || !good.EfficiencyValid || good.EfficiencyReason != "ok" ||
		good.Efficiency == nil || math.Abs(*good.Efficiency-93.8) > 0.05 {
		t.Fatalf("eligible night: %+v", good)
	}
	if short.EfficiencyValid || short.Efficiency != nil || short.EfficiencyReason == "" {
		t.Fatalf("ineligible night: %+v", short)
	}

	// Parity with /api/metrics/data for every stage, and its new summary.
	for metric, field := range map[string]*float64{
		"sleep_total": good.AsleepHours, "sleep_deep": good.DeepHours, "sleep_rem": good.REMHours,
		"sleep_core": good.CoreHours, "sleep_awake": good.AwakeHours,
	} {
		var data clientapi.MetricDataResponse
		get(handler.metricData, "/api/metrics/data?metric="+metric+"&bucket=day&from=2026-10-04&to=2026-10-04", &data)
		if len(data.Points) != 1 || field == nil || data.Points[0].Qty != *field {
			t.Fatalf("%s: metrics/data=%+v nights=%v", metric, data.Points, field)
		}
		if s := data.Summary; s == nil || s.Last != data.Points[0].Qty || s.Min != s.Max || s.Points != 1 || s.Aggregation != data.Agg {
			t.Fatalf("%s summary: %+v", metric, s)
		}
	}
	if good.UnspecifiedHours != nil {
		t.Fatalf("unspecified must be omitted when absent: %+v", good)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/sleep/nights?from=2026-10-05&to=2026-10-01", nil)
	req = req.WithContext(ctxdb.WithDB(req.Context(), db, schema))
	w := httptest.NewRecorder()
	handler.sleepNights(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("descending range: %d", w.Code)
	}
}
