package ui

import (
	"encoding/json"
	"errors"
	"slices"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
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
	// Released apps (catalog 2-9) get the overview in blocks they know. The
	// fixture has no history: the comparison reports insufficient data.
	last := len(view.Blocks) - 1
	if !view.Enabled || view.Range == nil || view.Range.Selected != 90 || len(view.Params) != 1 || view.Params["days"] != "90" ||
		view.Blocks[0].Callout == nil || view.Blocks[2].ID != "trends.compare" || view.Blocks[2].List == nil || view.Blocks[last].ID != "trends.sections" {
		t.Fatalf("screen: %+v", view)
	}
	var catalogue clientapi.SectionsResponse
	if err := json.Unmarshal(f.get(t, "/api/sections?lang=en"), &catalogue); err != nil {
		t.Fatal(err)
	}
	rows := view.Blocks[last].List.Rows
	if len(rows) != len(catalogue.Sections) {
		t.Fatalf("got %d sections, want %d", len(rows), len(catalogue.Sections))
	}
	for i, s := range catalogue.Sections {
		row := rows[i]
		if row.Title != s.Title || row.Subtitle != s.Subtitle || row.Icon != s.Icon || row.Navigation == nil || row.Navigation.Params["section"] != s.Key {
			t.Fatalf("row %d: %+v", i, row)
		}
	}
	// Catalog 10: the overview validates against the real reads and keeps
	// the same section rows; the fixture database has no history, so the
	// comparison reports insufficient data instead of failing.
	overview := get("10")
	if err := overview.ValidateCatalog(10); err != nil {
		t.Fatal(err)
	}
	var hasCompare bool
	for _, b := range overview.Blocks {
		if b.Comparison != nil {
			hasCompare = true
			for _, row := range b.Comparison.Rows {
				if row.Days != 90 || row.Status == "" {
					t.Fatalf("row: %+v", row)
				}
			}
		}
	}
	if !overview.Enabled || overview.Catalog != 10 || !hasCompare {
		t.Fatalf("overview: %+v", overview)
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

func TestTrendsSignalPoints(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	signals := []health.DaySignals{
		{Date: "2026-12-10", LoadPct: f(40), DayStress: f(55), StressState: storage.StressStateIndex},
		{Date: "2026-12-11", LoadPct: f(0), DayStress: f(70), StressState: storage.StressStateInsufficient},
		{Date: "2026-12-12", DayStress: f(30), StressState: storage.StressStateIndex},
		{Date: "2026-12-13", StressState: storage.StressStateNone},
	}
	got := trendsSignalPoints(signals, nil)
	want := []storage.TrendPeriodPoint{
		{Metric: "load", Date: "2026-12-10", Value: 40}, {Metric: "day_stress", Date: "2026-12-10", Value: 55},
		{Metric: "load", Date: "2026-12-11", Value: 0}, {Metric: "day_stress", Date: "2026-12-12", Value: 30},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if trendsSignalPoints(signals, errors.New("x")) != nil {
		t.Fatal("a read error leaves the series out")
	}
}
