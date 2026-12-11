package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	api "health-receiver/internal/api"
)

func TestTodayScreenRouteAndDecisionInputs(t *testing.T) {
	routes, screen := screenReadsFixture(t), screenReadsFixture(t)
	const path = "/api/screens/today?lang=en&days=90&section=sleep&catalog="
	read := func(catalog string) api.ScreenView {
		t.Helper()
		var view api.ScreenView
		if err := json.Unmarshal(screen.get(t, path+catalog), &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	if read("2").Enabled {
		t.Fatal("flag off enabled Today")
	}
	if err := screen.db.SaveSettings(map[string]string{screenFlag(api.ScreenKeyToday): "true"}); err != nil {
		t.Fatal(err)
	}
	if read("1").Enabled {
		t.Fatal("catalog 1 enabled Today")
	}
	routes.get(t, "/api/health-briefing?lang=en")
	routes.get(t, "/api/today-insights?lang=en")
	view := read("2")
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if !view.Enabled || view.Range != nil || len(view.Params) != 0 || view.Hero == nil || view.Hero.RingRow == nil || len(view.Hero.RingRow.Items) != 3 {
		t.Fatalf("Today envelope %+v", view)
	}
	if len(view.Blocks) < 3 || view.Blocks[0].Callout == nil || view.Blocks[len(view.Blocks)-1].InsightSlot == nil || view.Blocks[len(view.Blocks)-1].InsightSlot.Slot != "today" || !slices.ContainsFunc(view.Blocks, func(b api.ScreenBlock) bool { return b.ID == "today.monitor" }) {
		t.Fatalf("Today body %+v", view.Blocks)
	}
	want := slices.Compact(metricsOf(routes.journalSet(t)))
	got := slices.Compact(metricsOf(screen.journalSet(t)))
	if !slices.Contains(want, "insight_day") || !slices.Contains(want, "today_briefing") || !slices.Equal(want, got) {
		t.Fatalf("decision metrics: routes %v, Today %v", want, got)
	}
	if _, err := screen.admin.Exec(t.Context(), `ALTER TABLE hourly_metrics RENAME TO hourly_metrics_unavailable`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, path+"2", nil)
	req.Header.Set("X-API-Key", "screen-reads")
	w := httptest.NewRecorder()
	screen.mux.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("required read failure returned %d", w.Code)
	}
}
