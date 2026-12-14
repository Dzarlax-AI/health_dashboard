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
	for _, catalog := range []string{"3", "4", "99"} {
		v := read(catalog)
		expected, index := 4, 1
		if catalog == "3" {
			expected, index = 3, len(v.Blocks)-1
		}
		if err := v.ValidateCatalog(expected); err != nil || index < 0 || index >= len(v.Blocks) || v.Blocks[index].ID != "today.insight" {
			t.Fatalf("catalog %s: invalid overview position or response: %v", catalog, err)
		}
	}
	failed := screenReadsFixture(t)
	if err := failed.db.SaveSettings(map[string]string{screenFlag(api.ScreenKeyToday): "true"}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(metricsOf(failed.journalSet(t)), "insight_day") {
		t.Fatal("failure fixture already has an insight_day receipt")
	}
	// Reject only the briefing's receipt. PostgreSQL sequences advance even
	// when the insert rolls back, so Today insights can write its own receipt.
	if _, err := failed.admin.Exec(t.Context(), `
		CREATE SEQUENCE insight_receipt_attempt;
		CREATE FUNCTION reject_first_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('insight_receipt_attempt') = 1 THEN RAISE EXCEPTION 'briefing receipt refused'; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER reject_first_receipt BEFORE INSERT ON hdbt_decision_inputs
		FOR EACH ROW WHEN (NEW.metric = 'insight_day') EXECUTE FUNCTION reject_first_receipt()`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, path+"2", nil)
	req.Header.Set("X-API-Key", "screen-reads")
	w := httptest.NewRecorder()
	failed.mux.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("required read failure returned %d", w.Code)
	}
	if !slices.Contains(metricsOf(failed.journalSet(t)), "insight_day") {
		t.Fatal("missing insight_day receipt after briefing failure")
	}
}
