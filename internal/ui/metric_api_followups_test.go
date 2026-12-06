package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/storage"
)

var colorTokens = []string{"heart", "cardio", "activity", "sleep", "readiness", "warn", "good", "danger"}

func TestSectionChartsCarryDomainColorToken(t *testing.T) {
	want := map[string]string{
		"sc-hrv": "heart", "sc-rhr": "heart", "sc-ready": "readiness", "sc-sleep": "sleep",
		"sc-steps": "activity", "sc-cal": "activity", "sc-ex": "activity",
		"sc-spo2": "cardio", "sc-vo2": "cardio", "sc-resp": "cardio",
	}
	seen := 0
	for key := range sectionMeta {
		for _, c := range sectionCharts(key, "en") {
			seen++
			if !slices.Contains(colorTokens, c.ColorToken) || want[c.ID] != c.ColorToken {
				t.Fatalf("%s/%s token=%q want %q", key, c.ID, c.ColorToken, want[c.ID])
			}
		}
	}
	if seen != len(want) {
		t.Fatalf("charts=%d want %d", seen, len(want))
	}
}

// Existing section chart fields are unchanged and the token is purely additive.
func TestSectionChartJSONIsAdditive(t *testing.T) {
	old := clientapi.SectionChart{Metric: "heart_rate_variability", Agg: "AVG", Label: "HRV", Unit: "ms", Color: "#e11d48", ColorDark: "#fb7185", Type: "line"}
	raw, _ := json.Marshal(old)
	if string(raw) != `{"metric":"heart_rate_variability","agg":"AVG","label":"HRV","unit":"ms","color":"#e11d48","color_dark":"#fb7185","type":"line"}` {
		t.Fatalf("unexpected JSON without token: %s", raw)
	}
	old.ColorToken = "heart"
	var m map[string]any
	raw, _ = json.Marshal(old)
	_ = json.Unmarshal(raw, &m)
	if m["color_token"] != "heart" || m["color"] != "#e11d48" {
		t.Fatalf("token JSON: %s", raw)
	}
}

func TestMetricAxisHint(t *testing.T) {
	for _, tc := range []struct {
		metric string
		lo, hi float64
		ok     bool
	}{
		{"blood_oxygen_saturation", 80, 100, true},
		{"body_fat_percentage", 0, 100, true},
		{"walking_steadiness", 0, 100, true},
		{"step_count", 0, 0, false},
		{"heart_rate", 0, 0, false},
		{"blood_alcohol_content", 0, 0, false},
		{"not_a_metric", 0, 0, false},
	} {
		var lo, hi float64
		pl, ph := metricAxisPtrs(tc.metric)
		ok := pl != nil && ph != nil
		if ok {
			lo, hi = *pl, *ph
		}
		if lo != tc.lo || hi != tc.hi || ok != tc.ok {
			t.Errorf("%s: got %v %v %v", tc.metric, lo, hi, ok)
		}
	}
}

func TestMetricAPIFollowupsDB(t *testing.T) {
	db, schema, cleanup := testTenantDB(t)
	defer cleanup()
	if _, err := sharedTenantPool.Exec(t.Context(), `ALTER TABLE metric_points ADD COLUMN IF NOT EXISTS quality TEXT NOT NULL DEFAULT 'ok'`); err != nil {
		t.Fatal(err)
	}
	id, err := db.InsertRaw(storage.Record{ContentType: "application/json", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC()
	day := func(back int) string { return today.AddDate(0, 0, -back).Format(time.DateOnly) }
	var points []storage.MetricPoint
	for _, back := range []int{1, 2, 3, 40} {
		points = append(points,
			storage.MetricPoint{MetricName: "sleep_total", Units: "hr", Date: day(back) + " 07:00:00 +0000", Qty: 7, Source: "Watch"},
			storage.MetricPoint{MetricName: "sleep_core", Units: "hr", Date: day(back) + " 07:00:00 +0000", Qty: 7, Source: "Watch"},
			storage.MetricPoint{MetricName: "blood_oxygen_saturation", Units: "%", Date: day(back) + " 07:00:00 +0000", Qty: 96, Source: "Watch"},
		)
	}
	if err := db.InsertPoints(id, points); err != nil {
		t.Fatal(err)
	}
	for _, p := range points {
		if _, err := sharedTenantPool.Exec(t.Context(), `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,min_val,max_val,sample_count)
			VALUES ($1,$2,$3,$4,$4,$4,1)`, p.MetricName, p.Date[:13]+":00", p.Source, p.Qty); err != nil {
			t.Fatal(err)
		}
	}
	h := &Handler{}
	call := func(route http.HandlerFunc, path string) (int, []byte) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(ctxdb.WithDB(req.Context(), db, schema))
		w := httptest.NewRecorder()
		route(w, req)
		return w.Code, w.Body.Bytes()
	}
	getMap := func(route http.HandlerFunc, path string) map[string]any {
		t.Helper()
		code, body := call(route, path)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, code, body)
		}
		var m map[string]any
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	// Sleep nights: days=N resolves against to/today; latest=1 ignores age.
	m := getMap(h.sleepNights, "/api/sleep/nights?days=5")
	if m["to"] != day(0) || m["from"] != day(4) || len(m["nights"].([]any)) != 3 {
		t.Fatalf("days=5: %v", m)
	}
	m = getMap(h.sleepNights, "/api/sleep/nights?days=5&from="+day(10)+"&to="+day(0))
	if m["from"] != day(10) {
		t.Fatalf("explicit from must win over days: %v", m)
	}
	m = getMap(h.sleepNights, "/api/sleep/nights?latest=1")
	nights := m["nights"].([]any)
	if len(nights) != 1 || nights[0].(map[string]any)["date"] != day(1) || m["from"] != day(1) || m["to"] != day(1) {
		t.Fatalf("latest=1: %v", m)
	}
	if code, _ := call(h.sleepNights, "/api/sleep/nights?days=0"); code != http.StatusBadRequest {
		t.Fatalf("days=0 status %d", code)
	}
	if code, _ := call(h.sleepNights, "/api/sleep/nights?days=367"); code != http.StatusBadRequest {
		t.Fatalf("days=367 status %d", code)
	}
	// Old request shape stays: default 30-day window, same fields.
	m = getMap(h.sleepNights, "/api/sleep/nights")
	if m["from"] != day(29) || m["to"] != day(0) || len(m["nights"].([]any)) != 3 {
		t.Fatalf("default window: %v", m)
	}

	// metrics/data: days window, echoed from/to, axis hints.
	m = getMap(h.metricData, "/api/metrics/data?metric=blood_oxygen_saturation&bucket=day&days=3")
	if m["from"] != day(2) || m["to"] != day(0) || m["axis_min"] != 80.0 || m["axis_max"] != 100.0 {
		t.Fatalf("days=3: %v", m)
	}
	if len(m["points"].([]any)) != 2 {
		t.Fatalf("days=3 points: %v", m["points"])
	}
	m = getMap(h.metricData, "/api/metrics/data?metric=sleep_total&bucket=day&days=3")
	if _, ok := m["axis_min"]; ok {
		t.Fatalf("no axis expected for sleep_total: %v", m)
	}
	// Without days, the window is the old 7-day default and the existing
	// fields equal the explicit-from/to answer.
	legacy := getMap(h.metricData, "/api/metrics/data?metric=sleep_total&bucket=day")
	explicit := getMap(h.metricData, "/api/metrics/data?metric=sleep_total&bucket=day&from="+day(7)+"&to="+day(0))
	for _, k := range []string{"metric", "bucket", "agg", "points", "summary"} {
		a, _ := json.Marshal(legacy[k])
		b, _ := json.Marshal(explicit[k])
		if string(a) != string(b) {
			t.Fatalf("%s differs: %s vs %s", k, a, b)
		}
	}
	if code, _ := call(h.metricData, "/api/metrics/data?metric=sleep_total&days=abc"); code != http.StatusBadRequest {
		t.Fatalf("bad days status %d", code)
	}

	// Energy history echoes the resolved window.
	for i, back := range []int{3, 2, 1} {
		if _, err := sharedTenantPool.Exec(t.Context(), `INSERT INTO daily_scores(date, energy_capacity, energy_eod_current, energy_drain, energy_verdict) VALUES ($1,80,60,20,'moderate')
			ON CONFLICT (date) DO UPDATE SET energy_verdict='moderate'`, day(back)); err != nil {
			t.Fatalf("daily_scores %d: %v", i, err)
		}
	}
	m = getMap(h.energyHistory, "/api/energy-history?days=30")
	if m["days"] != 30.0 || m["from"] != day(3) || m["to"] != day(1) || m["granularity"] != "day" {
		t.Fatalf("energy history: %v", m)
	}
}
