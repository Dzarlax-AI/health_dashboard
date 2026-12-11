package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	clientapi "health-receiver/internal/api"
)

func TestTrendsParams(t *testing.T) {
	for raw, want := range map[string]string{"": "30", "invalid": "30", "14": "30", "7": "7", "30": "30", "90": "90"} {
		got := trendsParams(url.Values{"days": {raw}, "unknown": {"1"}})
		if len(got) != 1 || got["days"] != want {
			t.Errorf("days %q: %v", raw, got)
		}
	}
}

func TestTrendsScreenRoute(t *testing.T) {
	f := screenReadsFixture(t)
	const path = "/api/screens/trends?lang=en&days=90&junk=1&catalog="
	get := func(catalog string) clientapi.ScreenView {
		t.Helper()
		var view clientapi.ScreenView
		if err := json.Unmarshal(f.get(t, path+catalog), &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	if get("2").Enabled {
		t.Fatal("enabled before opt-in")
	}
	if err := f.db.SaveSettings(map[string]string{screenFlag("trends"): "true"}); err != nil {
		t.Fatal(err)
	}
	if get("1").Enabled {
		t.Fatal("enabled for v1")
	}
	view := get("2")
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if !view.Enabled || view.Range == nil || view.Range.Selected != 90 || len(view.Params) != 1 || view.Params["days"] != "90" || len(view.Blocks) != 3 || view.Blocks[0].Stat == nil || view.Blocks[1].ChartLine == nil || view.Blocks[2].List == nil {
		t.Fatalf("screen: %+v", view)
	}
	var catalogue clientapi.SectionsResponse
	if err := json.Unmarshal(f.get(t, "/api/sections?lang=en"), &catalogue); err != nil {
		t.Fatal(err)
	}
	rows := view.Blocks[2].List.Rows
	if len(rows) != len(catalogue.Sections) {
		t.Fatalf("got %d sections, want %d", len(rows), len(catalogue.Sections))
	}
	for i, s := range catalogue.Sections {
		row := rows[i]
		if row.Title != s.Title || row.Subtitle != s.Subtitle || row.Icon != s.Icon || row.Navigation == nil || row.Navigation.Params["section"] != s.Key {
			t.Fatalf("row %d: %+v", i, row)
		}
	}
	if _, err := f.admin.Exec(t.Context(), `ALTER TABLE hourly_metrics RENAME TO hourly_metrics_gone`); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, path+"2", nil)
	r.Header.Set("X-API-Key", "screen-reads")
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed required read: %d %s", w.Code, w.Body.String())
	}
}
