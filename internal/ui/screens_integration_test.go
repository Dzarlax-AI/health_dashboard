package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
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

	// A client without catalog=2 gets exactly the v1 bytes; catalog=2 only
	// adds the echoed catalog; a larger value is the server maximum.
	raw := func(path string) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetPathValue("key", "sleep")
		req = req.WithContext(ctxdb.WithDB(req.Context(), db, schema))
		w := httptest.NewRecorder()
		handler.screen(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	v1 := raw("/api/screens/sleep?lang=ru")
	for _, path := range []string{"/api/screens/sleep?lang=ru&catalog=1", "/api/screens/sleep?lang=ru&catalog=x", "/api/screens/sleep?lang=ru&catalog=0"} {
		got := raw(path)
		// generated_at differs by the second at most; compare without it.
		if stripGeneratedAt(got) != stripGeneratedAt(v1) {
			t.Errorf("%s differs from the v1 response", path)
		}
	}
	var latest clientapi.ScreenView
	if err := json.Unmarshal(raw("/api/screens/sleep?lang=ru&catalog=99"), &latest); err != nil {
		t.Fatal(err)
	}
	if latest.Catalog != clientapi.ScreenCatalogMax || latest.Params != nil || latest.Range != nil || latest.Hero == nil || len(latest.Blocks) != len(view.Blocks) {
		t.Fatalf("catalog 99: catalog %d params %v range %v blocks %d", latest.Catalog, latest.Params, latest.Range, len(latest.Blocks))
	}
	if err := latest.ValidateCatalog(clientapi.ScreenCatalogMax); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(v1), `"catalog"`) {
		t.Error("the v1 response carries catalog")
	}

	// A screen that needs a newer catalog answers enabled=false below it.
	t.Cleanup(func() {
		delete(screenRegistry, "sleep_probe")
		clientapi.ScreenKeys = slices.DeleteFunc(clientapi.ScreenKeys, func(k string) bool { return k == "sleep_probe" })
	})
	screenRegistry["sleep_probe"] = screenSpec{
		flag: screenFlag("sleep_probe"), minCatalog: 2,
		params: func(q url.Values) map[string]string {
			if q.Get("days") == "30" {
				return map[string]string{"days": "30"}
			}
			return map[string]string{"days": "7"}
		},
		compose: func(*Handler, context.Context, *storage.DB, string, string, int, map[string]string) (clientapi.ScreenView, error) {
			return clientapi.ScreenView{Key: "sleep_probe", Enabled: true, Lang: "en", Blocks: []clientapi.ScreenBlock{}}, nil
		},
	}
	clientapi.ScreenKeys = append(clientapi.ScreenKeys, "sleep_probe")
	if err := db.SaveSettings(map[string]string{screenFlag("sleep_probe"): "true"}); err != nil {
		t.Fatal(err)
	}
	probe := func(query string) clientapi.ScreenView {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/screens/sleep_probe"+query, nil)
		req.SetPathValue("key", "sleep_probe")
		req = req.WithContext(ctxdb.WithDB(req.Context(), db, schema))
		w := httptest.NewRecorder()
		handler.screen(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("probe%s: %d %s", query, w.Code, w.Body.String())
		}
		var out clientapi.ScreenView
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := probe("?catalog=1"); out.Enabled {
		t.Errorf("v1 client got a v2 screen: %+v", out)
	}
	if out := probe(""); out.Enabled {
		t.Errorf("client without catalog got a v2 screen: %+v", out)
	}
	if out := probe("?catalog=2&days=30&junk=1"); !out.Enabled || out.Catalog != 2 || out.Params["days"] != "30" || len(out.Params) != 1 {
		t.Errorf("v2 probe: %+v", out)
	}
	if out := probe("?catalog=2&days=abc"); out.Params["days"] != "7" {
		t.Errorf("invalid param value must fall back to the default: %+v", out.Params)
	}
}

var generatedAtField = regexp.MustCompile(`"generated_at":\s*"[^"]*"`)

func stripGeneratedAt(b []byte) string { return generatedAtField.ReplaceAllString(string(b), "") }
