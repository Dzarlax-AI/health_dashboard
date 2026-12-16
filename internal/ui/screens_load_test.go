package ui

import (
	"testing"
	"time"

	"health-receiver/internal/api"
	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

func fp(v float64) *float64 { return &v }
func ip(v int) *int         { return &v }

func loadView(t *testing.T, sig *health.DaySignals, catalog int, lang string) api.ScreenView {
	t.Helper()
	b := &health.BriefingResponse{Date: "2026-03-18"}
	view := screens.BuildEnergy(screens.EnergyInput{Briefing: b, Signals: sig, Catalog: catalog, Lang: lang, Days: 7, WindowEnd: "2026-03-18", GeneratedAt: time.Now()})
	if catalog >= api.ScreenCatalogV9 {
		view.Panels = presentLoadPanels(sig, lang)
	}
	filterLoadCards(&view, view.Panels)
	return view
}

func loadCards(view api.ScreenView) []api.ScreenValueCard {
	for _, block := range view.Blocks {
		if block.ID == "energy.load" {
			return block.ValueCards.Items
		}
	}
	return nil
}

func TestLoadPanelsFromGridDaySignals(t *testing.T) {
	for _, lang := range []string{"en", "ru", "sr"} {
		sig := &health.DaySignals{Date: "2026-03-18", AsOfHour: ip(13), Partial: true, LoadPct: fp(61.6), DayStress: fp(40.2), RestHours: ip(5), StressState: storage.StressStateIndex}
		view := loadView(t, sig, api.ScreenCatalogV9, lang)
		panels := view.Panels
		if len(panels) != 2 || panels[0].Key != "strain" || panels[1].Key != "stress" || panels[0].Value.Text != "62 %" || panels[1].Value.Text != "40 / 100" {
			t.Fatalf("%s: %+v", lang, panels)
		}
		if panels[0].RuleVersion != "grid_load_v1" || panels[1].RuleVersion != "grid_rule_3" || panels[0].Date != "2026-03-18" || panels[1].Date != "2026-03-18" {
			t.Fatalf("stamps: %+v", panels)
		}
		cards := loadCards(view)
		if len(cards) != 2 || cards[0].ValueText == "" || cards[1].ValueText == "" || cards[0].AsOf != "2026-03-18" || cards[1].AsOf != "2026-03-18" {
			t.Fatalf("cards: %+v", cards)
		}
	}
}

func TestLoadCardsStressStatesNeverZero(t *testing.T) {
	today := &health.DaySignals{Date: "2026-03-18", AsOfHour: ip(8), Partial: true, LoadPct: fp(20), StressState: storage.StressStateAccruing}
	for _, tc := range []struct {
		state, want string
		rest        *int
	}{
		{storage.StressStateAccruing, "копится, к 09:00", nil},
		{storage.StressStatePreliminary, "предварительно", ip(2)},
		{storage.StressStateColdBaseline, "копим твой привычный уровень", nil},
		{storage.StressStateMissingSteps, "не хватает данных о шагах", nil},
		{storage.StressStateNone, "пока не оценивается", nil},
	} {
		sig := *today
		sig.StressState, sig.RestHours = tc.state, tc.rest
		view := loadView(t, &sig, api.ScreenCatalogV9, "ru")
		cards := loadCards(view)
		if len(cards) != 2 || cards[1].ValueText != tc.want || cards[1].ValueText == "0" {
			t.Fatalf("%s: %+v", tc.state, cards)
		}
		if len(view.Panels) != 2 || view.Panels[1].Status != "partial" || view.Panels[1].Value.Text == "" {
			t.Fatalf("%s panels: %+v", tc.state, view.Panels)
		}
	}
	// A past day keeps its own date; stress "insufficient" is a past-day state.
	past := &health.DaySignals{Date: "2026-03-16", LoadF4: ip(55), StressState: storage.StressStateInsufficient}
	view := loadView(t, past, api.ScreenCatalogV9, "en")
	cards := loadCards(view)
	if len(cards) != 2 || cards[0].ValueText != "55" || cards[0].AsOf != "2026-03-16" || view.Panels[0].Date != "2026-03-16" || view.Panels[0].Value.Text != "55 / 100" {
		t.Fatalf("past day: %+v %+v", cards, view.Panels)
	}
}

func TestLoadCardsLegacyCatalogAndGaps(t *testing.T) {
	// Catalog 2 (released iOS) gets the same card ids; no panels there.
	sig := &health.DaySignals{Date: "2026-03-18", LoadPct: fp(80), DayStress: fp(25), RestHours: ip(6), StressState: storage.StressStateIndex}
	view := loadView(t, sig, 2, "en")
	if cards := loadCards(view); len(cards) != 2 || cards[0].Icon != "activity" || cards[1].Icon != "waveform" || view.Panels != nil {
		t.Fatalf("catalog 2: %+v", cards)
	}
	// No load: no strain card (never 0), the stress card stays.
	sig = &health.DaySignals{Date: "2026-03-18", DayStress: fp(25), RestHours: ip(6), StressState: storage.StressStateIndex}
	view = loadView(t, sig, api.ScreenCatalogV9, "en")
	if cards := loadCards(view); len(cards) != 1 || cards[0].Icon != "waveform" || len(view.Panels) != 1 || view.Panels[0].Key != "stress" {
		t.Fatalf("no load: %+v %+v", cards, view.Panels)
	}
	view = loadView(t, nil, api.ScreenCatalogV9, "en")
	if loadCards(view) != nil || view.Panels != nil {
		t.Fatal("no signals, no load block")
	}
	// A card whose date has no matching panel is dropped for catalog 9.
	b := &health.BriefingResponse{Date: "2026-03-18"}
	v := screens.BuildEnergy(screens.EnergyInput{Briefing: b, Signals: sig, Catalog: api.ScreenCatalogV9, Lang: "en", Days: 7, WindowEnd: "2026-03-18", GeneratedAt: time.Now()})
	filterLoadCards(&v, []explain.ExplanationView{{Key: "stress", Date: "2026-03-17"}})
	if loadCards(v) != nil {
		t.Fatal("stale panel date matched")
	}
}
