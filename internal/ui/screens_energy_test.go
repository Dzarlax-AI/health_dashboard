package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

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
	if _, err := f.admin.Exec(t.Context(), `ALTER TABLE grid_daily_composites RENAME COLUMN load_pct TO unavailable_load_pct`); err != nil {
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

func TestEnergyScreenGridTimelineAndLoadPanels(t *testing.T) {
	f := screenReadsFixture(t)
	if err := f.db.SaveSettings(map[string]string{"screen_config_energy_enabled": "true"}); err != nil {
		t.Fatal(err)
	}
	_, today := f.db.EnergyHistoryWindowFor(t.Context(), 7)
	prev := time.Now().AddDate(0, 0, -1).Format(time.DateOnly)
	if d, err := time.Parse(time.DateOnly, today); err == nil {
		prev = d.AddDate(0, 0, -1).Format(time.DateOnly)
	}
	hourStart := time.Now().UTC().Truncate(time.Hour).Add(-3 * time.Hour)
	for _, r := range []struct {
		date string
		hour int
		at   time.Time
		bank int
	}{{prev, 22, hourStart.Add(-26 * time.Hour), 30}, {today, 1, hourStart, 71}} {
		if _, err := f.admin.Exec(t.Context(), `INSERT INTO grid_hourly_composites(date, local_hour, hour_utc, energy_bank, load_pct, day_stress_so_far, computed_at)
			VALUES($1,$2,$3,$4,57.4,NULL,now())`, r.date, r.hour, r.at, r.bank); err != nil {
			t.Fatal(err)
		}
	}
	// A live bank flagged unusable: past grid hours must still be drawn.
	if err := f.db.SaveEnergyBankSnapshot(today, &health.EnergyBank{Capacity: 80, Current: 62, DrainSoFar: 18, ActionVerdict: "moderate", Flags: []string{"missing_sleep_input"}}); err != nil {
		t.Fatal(err)
	}
	var v api.ScreenView
	if err := json.Unmarshal(f.get(t, "/api/screens/energy?lang=ru&days=7&catalog=9"), &v); err != nil {
		t.Fatal(err)
	}
	if err := v.ValidateCatalog(9); err != nil {
		t.Fatal(err)
	}
	if len(v.Timeline) == 0 || v.Timeline[0].Date != today || v.Timeline[0].Points[0].Time != "02:00" || v.Timeline[0].Points[0].Value != 71 {
		t.Fatalf("grid timeline: %+v", v.Timeline)
	}
	if len(v.Panels) != 2 || v.Panels[0].Key != "strain" || v.Panels[0].Date != today || v.Panels[0].Value.Text != "57 %" || v.Panels[1].Key != "stress" {
		t.Fatalf("panels: %+v", v.Panels)
	}
	cards := []api.ScreenValueCard(nil)
	for _, b := range v.Blocks {
		if b.ID == "energy.load" {
			cards = b.ValueCards.Items
		}
	}
	if len(cards) != 2 || cards[0].ValueText != "57" || cards[1].ValueText == "" || cards[1].ValueText == "0" {
		t.Fatalf("load cards: %+v", cards)
	}
}

// Without a live bank today (nothing synced yet) the energy screen still
// serves the grid timeline and yesterday's load panels with their own date,
// instead of failing validation (503).
func TestEnergyScreenWithoutLiveBankServesGrid(t *testing.T) {
	f := screenReadsFixture(t)
	if err := f.db.SaveSettings(map[string]string{"screen_config_energy_enabled": "true"}); err != nil {
		t.Fatal(err)
	}
	_, today := f.db.EnergyHistoryWindowFor(t.Context(), 7)
	d, err := time.Parse(time.DateOnly, today)
	if err != nil {
		t.Fatal(err)
	}
	prev := d.AddDate(0, 0, -1).Format(time.DateOnly)
	at := time.Now().UTC().Truncate(time.Hour).Add(-20 * time.Hour)
	if _, err := f.admin.Exec(t.Context(), `INSERT INTO grid_hourly_composites(date, local_hour, hour_utc, energy_bank, computed_at)
		VALUES($1, 20, $2, 44, now())`, prev, at); err != nil {
		t.Fatal(err)
	}
	if _, err := f.admin.Exec(t.Context(), `INSERT INTO grid_daily_composites(date, load_pct, energy_eod, day_stress, rest_hours, computed_at)
		VALUES($1, 81.2, 44, 25, 8, now())`, prev); err != nil {
		t.Fatal(err)
	}
	var v api.ScreenView
	if err := json.Unmarshal(f.get(t, "/api/screens/energy?lang=ru&days=7&catalog=9"), &v); err != nil {
		t.Fatal(err)
	}
	if err := v.ValidateCatalog(9); err != nil {
		t.Fatal(err)
	}
	if len(v.Panels) != 2 || v.Panels[0].Date != prev {
		t.Fatalf("panels: %+v", v.Panels)
	}
}
