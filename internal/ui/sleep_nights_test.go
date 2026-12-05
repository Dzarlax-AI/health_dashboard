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
	addFrom := func(source, date string, values map[string]float64) {
		for metric, qty := range values {
			points = append(points, storage.MetricPoint{MetricName: metric, Units: "hr", Date: date + " 07:00:00 +0000", Qty: qty, Source: source})
		}
	}
	add := func(date string, values map[string]float64) { addFrom("Watch", date, values) }
	// Eligible staged night with awake time.
	add("2026-10-04", map[string]float64{"sleep_total": 7.5, "sleep_deep": 1.5, "sleep_rem": 1.5, "sleep_core": 4.5, "sleep_awake": 0.5})
	// Short night: ineligible, total out of range.
	add("2026-10-05", map[string]float64{"sleep_total": 2, "sleep_core": 2, "sleep_awake": 0.2})
	// Coarse-only night: one source with only unspecified asleep time.
	addFrom("RingConn", "2026-10-06", map[string]float64{"sleep_total": 6.5, "sleep_unspecified": 6.5})
	// Two sources, no divergence: the watch wins and its stages are served.
	addFrom("Apple Watch Ultra", "2026-10-07", map[string]float64{"sleep_total": 7, "sleep_deep": 1.2, "sleep_rem": 1.3, "sleep_core": 4.5, "sleep_awake": 0.4})
	addFrom("RingConn", "2026-10-07", map[string]float64{"sleep_total": 7.5, "sleep_unspecified": 7.5})
	// Two sources that diverge (>1.4x, MIN > 1h): the canonical pick is the
	// lower total, a coarse ring night, so the watch stages must not leak in.
	addFrom("Apple Watch Ultra", "2026-10-08", map[string]float64{"sleep_total": 7, "sleep_deep": 1.2, "sleep_rem": 1.3, "sleep_core": 4.5})
	addFrom("RingConn", "2026-10-08", map[string]float64{"sleep_total": 4, "sleep_unspecified": 4})
	// Two sources with exactly equal totals: the pick does not name one device.
	addFrom("Apple Watch X", "2026-10-09", map[string]float64{"sleep_total": 6, "sleep_core": 6})
	addFrom("Other Band", "2026-10-09", map[string]float64{"sleep_total": 6, "sleep_unspecified": 6})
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
	get(handler.sleepNights, "/api/sleep/nights?from=2026-10-01&to=2026-10-09", &nights)
	if len(nights.Nights) != 6 {
		t.Fatalf("nights: %+v", nights)
	}
	good, short := nights.Nights[0], nights.Nights[1]
	byDate := map[string]clientapi.SleepNight{}
	for _, n := range nights.Nights {
		byDate[n.Date] = n
	}
	wantSource := func(n clientapi.SleepNight, source string, measured bool) {
		t.Helper()
		if n.Source == nil || *n.Source != source || n.StagesMeasured == nil || *n.StagesMeasured != measured {
			t.Fatalf("%s: source/stages_measured: %+v", n.Date, n)
		}
	}
	// Staged single-source night.
	wantSource(good, "Watch", true)
	if good.DeepHours == nil || *good.DeepHours != 1.5 {
		t.Fatalf("staged night deep: %+v", good)
	}
	// Coarse-only night: no stage fields at all.
	coarse := byDate["2026-10-06"]
	wantSource(coarse, "RingConn", false)
	if coarse.DeepHours != nil || coarse.REMHours != nil || coarse.CoreHours != nil || coarse.UnspecifiedHours == nil || *coarse.AsleepHours != 6.5 {
		t.Fatalf("coarse night: %+v", coarse)
	}
	// Multi-source, no divergence: watch priority.
	multi := byDate["2026-10-07"]
	wantSource(multi, "Apple Watch Ultra", true)
	if *multi.AsleepHours != 7 || multi.UnspecifiedHours != nil || multi.CoreHours == nil || *multi.CoreHours != 4.5 {
		t.Fatalf("multi-source night: %+v", multi)
	}
	// Multi-source, divergent: the lower coarse total is the canonical pick.
	diverge := byDate["2026-10-08"]
	wantSource(diverge, "RingConn", false)
	if *diverge.AsleepHours != 4 || diverge.DeepHours != nil || diverge.REMHours != nil || diverge.CoreHours != nil {
		t.Fatalf("divergent night: %+v", diverge)
	}
	// Tie on the picked total: source and stages_measured are omitted.
	if tie := byDate["2026-10-09"]; tie.Source != nil || tie.StagesMeasured != nil {
		t.Fatalf("ambiguous night: %+v", tie)
	}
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
