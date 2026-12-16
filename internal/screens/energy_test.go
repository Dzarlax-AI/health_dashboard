package screens

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

func TestEnergyComposedFixture(t *testing.T) {
	in := EnergyInput{Catalog: 2, Lang: "ru", Days: 14, GeneratedAt: now,
		Briefing: &health.BriefingResponse{Date: "2026-12-11", EnergyBank: &health.EnergyBank{ValueDate: "2026-12-10", Current: 61, MorningLevel: i(77), DrainSoFar: 16, Strain: 99, Stress: 98, ExplanationKey: "energy", VerdictLabel: "Умеренная нагрузка", VerdictReason: "Запас энергии снизился с утра.", FlagDetails: []health.FlagDetail{{Label: "Мало сна", Description: "Ночь была короче обычной."}}}},
		Signals:  &health.DaySignals{Date: "2026-12-11", AsOfHour: i(6), Partial: true, LoadPct: f(21.4), StressState: storage.StressStateAccruing},
		History:  []storage.EnergyHistoryDay{{Date: "2026-12-05", CurrentEOD: i(0), Capacity: i(73)}, {Date: "2026-12-08", Capacity: i(88)}, {Date: "2026-12-10", CurrentEOD: i(61), Capacity: i(77)}}}
	view := BuildEnergy(in)
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	assertNoPlaceholders(t, view)
	if view.Date != "2026-12-10" || view.Hero.AsOf != view.Date || view.Hero.Ring.ValueText != "61" || view.Hero.Action.Date != "2026-12-11" {
		t.Fatalf("held energy: %+v", view.Hero)
	}
	if !slices.Equal(ids(view), []string{"energy.balance", "energy.insight", "energy.verdict", "energy.load", "energy.history", "energy.flags"}) {
		t.Fatal(ids(view))
	}
	chart := view.Blocks[4].ChartBar
	if len(chart.Points) != 3 || len(chart.Points[1].Values) != 0 || chart.Points[0].Text != "0" || *chart.Axis.Max != 88 {
		t.Fatalf("sparse history: %+v", chart)
	}
	assertScreenGolden(t, view, "v2_energy_composed.json")
	in.Catalog = 3
	view = BuildEnergy(in)
	if err := view.ValidateCatalog(3); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids(view), []string{"energy.balance", "energy.insight", "energy.verdict", "energy.load", "energy.history", "energy.details", "energy.flags"}) {
		t.Fatal(ids(view))
	}
	details := view.Blocks[5].List
	wantRows := []api.ScreenListRow{{Title: "10 декабря", ValueText: "61"}, {Title: "5 декабря", ValueText: "0"}}
	if details == nil || !details.Collapsed || !slices.Equal(details.Rows, wantRows) {
		t.Fatalf("unexpected snapshot list: %+v", details)
	}
	assertScreenGolden(t, view, "v3_energy_composed.json")
}

func assertScreenGolden(t *testing.T, view api.ScreenView, name string) {
	t.Helper()
	data, err := json.MarshalIndent(view, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	path := filepath.Join("..", "api", "testdata", "screens", name)
	if os.Getenv("UPDATE_SCREEN_FIXTURES") == "1" {
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	golden, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, golden) {
		t.Fatal("screen fixture differs from the composed response")
	}
}

func TestEnergyWithoutBank(t *testing.T) {
	in := EnergyInput{Catalog: 2, WindowEnd: "2026-12-11", Days: 7, Lang: "sr", GeneratedAt: now, Briefing: &health.BriefingResponse{Date: "2026-12-11", EnergyLatest: &health.DatedValue{Value: 49, Date: "2026-11-01"}}}
	view := BuildEnergy(in)
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if view.Date != "2026-11-01" || view.Hero.Ring.ValueText != "49" || view.Hero.Action != nil || !slices.Equal(ids(view), []string{"energy.history", "energy.insight"}) || view.Blocks[0].ChartBar.Caption == "" {
		t.Fatal(view)
	}
	in.Briefing = nil
	view = BuildEnergy(in)
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if view.Hero.Ring.Fraction != nil || view.Hero.Ring.ValueText == "0" {
		t.Fatal(view.Hero.Ring)
	}
}

func TestEnergyScreenUsesFinalGuidanceAfterLateSleep(t *testing.T) {
	b := &health.BriefingResponse{Date: "2026-12-11", EnergyBank: &health.EnergyBank{Current: 84, Capacity: 90, ActionVerdict: "moderate", VerdictReason: "uncapped"}, TodayGuidance: &health.DashboardTodayGuidance{Action: "moderate", Label: "Moderate", Reason: "Partial sleep"}}
	in := EnergyInput{Catalog: 2, Lang: "en", Days: 7, GeneratedAt: now, Briefing: b}
	view := BuildEnergy(in)
	if view.Hero.Ring.ValueText != "84" || view.Blocks[2].Callout.Body != "Partial sleep" || view.Blocks[2].Callout.Title != "Moderate" {
		t.Fatal(view)
	}
	b.TodayGuidance = nil
	if BuildEnergy(in).Blocks[2].Callout.Title != "uncapped" {
		t.Fatal("older response lost its reason")
	}
}

func TestEnergyLoadCardsFromGridSignals(t *testing.T) {
	build := func(sig *health.DaySignals, lang string, bank bool) []api.ScreenValueCard {
		b := &health.BriefingResponse{Date: "2026-12-11"}
		if bank {
			b.EnergyBank = &health.EnergyBank{Current: 61, Strain: 99, Stress: 98}
		}
		view := BuildEnergy(EnergyInput{Catalog: 2, Lang: lang, Days: 7, WindowEnd: "2026-12-11", GeneratedAt: now, Briefing: b, Signals: sig})
		if err := view.ValidateCatalog(2); err != nil {
			t.Fatal(err)
		}
		for _, block := range view.Blocks {
			if block.ID == "energy.load" {
				if block.AsOf != sig.Date {
					t.Fatalf("block as_of %q", block.AsOf)
				}
				return block.ValueCards.Items
			}
		}
		return nil
	}
	sig := &health.DaySignals{Date: "2026-12-09", LoadPct: f(130.4), DayStress: f(33.6), RestHours: i(6), StressElevated: true, StressState: storage.StressStateIndex}
	cards := build(sig, "ru", true)
	if len(cards) != 2 || cards[0].Title != "Нагрузка" || cards[0].ValueText != "130" || cards[1].Title != "Дневной стресс" || cards[1].ValueText != "34" || cards[1].Subtitle == "" || cards[1].AsOf != "2026-12-09" {
		t.Fatalf("index: %+v", cards)
	}
	// The old overnight stress and the bank's strain are gone; a missing bank changes nothing.
	if !slices.Equal(build(sig, "ru", false), cards) {
		t.Fatal("cards depend on today's bank")
	}
	sig = &health.DaySignals{Date: "2026-12-11", AsOfHour: i(13), Partial: true, LoadF4: i(40), StressState: storage.StressStateAccruing}
	cards = build(sig, "en", false)
	if len(cards) != 2 || cards[0].ValueText != "40" || cards[1].ValueText != "building up, by 14:00" {
		t.Fatalf("accruing: %+v", cards)
	}
	sig.LoadF4, sig.StressState = nil, storage.StressStatePreliminary
	if cards = build(sig, "sr", false); len(cards) != 1 || cards[0].ValueText != "okvirno" {
		t.Fatalf("no load: %+v", cards)
	}
	view := BuildEnergy(EnergyInput{Catalog: 2, Lang: "en", Days: 7, WindowEnd: "2026-12-11", GeneratedAt: now, Briefing: &health.BriefingResponse{Date: "2026-12-11", EnergyBank: &health.EnergyBank{Current: 61}}})
	if slices.Contains(ids(view), "energy.load") {
		t.Fatal("load block without signals")
	}
}


// A flag without reader text (backfilled) is not a row: an untitled row would
// make the whole energy screen invalid.
func TestEnergyFlagsSkipUntitledFlag(t *testing.T) {
	for _, tc := range []struct {
		flags []health.FlagDetail
		rows  int
	}{
		{[]health.FlagDetail{{Key: "backfilled"}}, 0},
		{[]health.FlagDetail{{Key: "backfilled"}, {Key: "acute_stress", Label: "Короткий скачок пульса", Description: "Ничего делать не нужно."}}, 1},
	} {
		in := EnergyInput{Catalog: 2, Lang: "ru", Days: 14, GeneratedAt: now,
			Briefing: &health.BriefingResponse{Date: "2026-12-11", EnergyBank: &health.EnergyBank{Current: 61, MorningLevel: i(77), ExplanationKey: "energy", FlagDetails: tc.flags}}}
		view := BuildEnergy(in)
		if err := view.ValidateCatalog(2); err != nil {
			t.Fatalf("%d flags: %v", len(tc.flags), err)
		}
		rows := 0
		for _, b := range view.Blocks {
			if b.ID == "energy.flags" {
				rows = len(b.List.Rows)
			}
		}
		if rows != tc.rows {
			t.Fatalf("%d flags: %d rows, want %d", len(tc.flags), rows, tc.rows)
		}
	}
}
