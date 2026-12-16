package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	api "health-receiver/internal/api"
	"health-receiver/internal/health"
)

func TestEnergyScreenParams(t *testing.T) {
	for raw, want := range map[string]string{"": "14", "7": "7", "14": "14", "30": "30", "90": "14", "x": "14", "0": "14"} {
		got := energyScreenParams(url.Values{"days": {raw}, "section": {"sleep"}})
		if len(got) != 1 || got["days"] != want {
			t.Errorf("%q: %v", raw, got)
		}
	}
}

func TestEnergyScreenRoute(t *testing.T) {
	f := screenReadsFixture(t)
	const path = "/api/screens/energy?lang=en&days=7&junk=1&catalog="
	read := func(catalog string) api.ScreenView {
		t.Helper()
		var v api.ScreenView
		if err := json.Unmarshal(f.get(t, path+catalog), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if read("2").Enabled {
		t.Fatal("enabled with flag off")
	}
	if err := f.db.SaveSettings(map[string]string{"screen_config_energy_enabled": "true"}); err != nil {
		t.Fatal(err)
	}
	if read("1").Enabled {
		t.Fatal("enabled below catalog 2")
	}
	_, today := f.db.EnergyHistoryWindowFor(t.Context(), 7)
	if err := f.db.SaveEnergyBankSnapshot(today, &health.EnergyBank{Capacity: 80, Current: 62, DrainSoFar: 18, ActionVerdict: "moderate"}); err != nil {
		t.Fatal(err)
	}
	if old := read("7"); old.Explanation != nil || old.Timeline != nil {
		t.Fatal("v8 detail leaked to v7")
	}
	if next := read("8"); next.Catalog != 8 || next.ValidateCatalog(8) != nil {
		t.Fatal("invalid catalog 8 response")
	}
	v := read("2")
	if err := v.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if !v.Enabled || v.Hero == nil || v.Hero.Ring == nil || len(v.Params) != 1 || v.Params["days"] != "7" || v.Range == nil || v.Range.Selected != 7 {
		t.Fatalf("enabled Energy view: %+v", v)
	}
	for _, id := range []string{"energy.insight", "energy.history"} {
		if !slices.ContainsFunc(v.Blocks, func(b api.ScreenBlock) bool { return b.ID == id }) {
			t.Fatalf("missing %s", id)
		}
	}
	if _, err := f.admin.Exec(t.Context(), `ALTER TABLE daily_scores RENAME COLUMN energy_eod_current TO unavailable_eod_current`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, path+"2", nil)
	req.Header.Set("X-API-Key", "screen-reads")
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed required read: HTTP %d: %s", w.Code, w.Body.String())
	}
}
