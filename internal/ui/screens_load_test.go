package ui

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/api"
	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/screens"
)

func TestLoadPanels(t *testing.T) {
	const day = "2026-03-18"
	z, zero := -1.0, 0.
	in := &health.EnergyLoadInputs{Date: day, Steps: 1200, UsualSteps: 6000, Kcal: 180, UsualKcal: 300, HRVZ: &z, RHRZ: &zero}
	bank := &health.EnergyBank{LoadInputs: in, Strain: 40, Stress: 50, DrainSoFar: 12, Flags: []string{"data_accruing"}}
	b := &health.BriefingResponse{Date: day, EnergyBank: bank}
	raw, err := json.Marshal(b)
	if err != nil || strings.Contains(string(raw), "UsualSteps") {
		t.Fatalf("load inputs exposed or marshal failed: %v", err)
	}
	for _, lang := range []string{"en", "ru", "sr"} {
		view := screens.BuildEnergy(screens.EnergyInput{Briefing: b, Catalog: api.ScreenCatalogV9, Lang: lang, Days: 7, WindowEnd: day, GeneratedAt: time.Now()})
		view.Panels = loadPanels(t.Context(), nil, b, lang)
		filterLoadCards(&view, view.Panels)
		if err := view.ValidateCatalog(api.ScreenCatalogV9); err != nil {
			t.Fatal(err)
		}
		panels := view.Panels
		if len(panels) != 2 || panels[0].Key != "strain" || panels[1].Key != "stress" || panels[0].Value.Text != "40 / 100" || panels[1].Value.Text != "50 / 100" {
			t.Fatalf("wrong load indices: %+v", panels)
		}
		for _, p := range panels {
			if p.Date != day || p.Lang != lang || p.Blocks[0].Type != explain.BlockSummary || len(p.Blocks[1].Items) != 2 {
				t.Fatalf("incomplete panel %+v", p)
			}
		}
		if factors := panels[1].Blocks[1].Items; factors[0].Detail == "" || factors[0].Detail == factors[1].Detail {
			t.Fatal("HRV and heart rate contributions conflated")
		}
		if panels[1].Blocks[2].Type != explain.BlockNotes {
			t.Fatal("no daytime coverage note")
		}
	}
	bank.ValueDate = "2026-03-17"
	if presentLoadPanels(b, nil, "en") != nil {
		t.Fatal("held date mixed with today")
	}
	bank.ValueDate = ""
	in.Date = "2026-03-17"
	if presentLoadPanels(b, nil, "en") != nil {
		t.Fatal("other day's observations shown")
	}
}

func TestLoadPanelsGapsAndLegacy(t *testing.T) {
	const day = "2026-03-18"
	zero := 0.
	in := &health.EnergyLoadInputs{Date: day}
	bank := &health.EnergyBank{LoadInputs: in}
	b := &health.BriefingResponse{Date: day, EnergyBank: bank}
	panels := func() []explain.ExplanationView { return presentLoadPanels(b, nil, "en") }
	cards := func(version int) int {
		view := screens.BuildEnergy(screens.EnergyInput{Briefing: b, Catalog: version, Lang: "en", Days: 7})
		filterLoadCards(&view, panels())
		for _, block := range view.Blocks {
			if block.ID == "energy.load" {
				return len(block.ValueCards.Items)
			}
		}
		return 0
	}
	if cards(8) != 2 || cards(9) != 0 {
		t.Fatal("unsupported zero or changed legacy cards")
	}
	in.HRVZ = &zero
	if cards(9) != 0 {
		t.Fatal("partial zero")
	}
	in.RHRZ = &zero
	if cards(9) != 1 || panels()[0].Value.Text != "0 / 100" {
		t.Fatal("measured zero lost")
	}
	in.Steps, in.UsualSteps = 300, 3000
	bank.Strain = 5
	if cards(9) != 2 || panels()[0].Status != "partial" || len(panels()[0].Blocks[1].Items) != 1 {
		t.Fatal("partial activity")
	}
	in.UsualSteps = math.Inf(1)
	bank.HRVZAbsent = true
	if cards(9) != 0 {
		t.Fatal("invalid inputs")
	}
}

func TestLoadPanelPulseOnlyForCoveredHours(t *testing.T) {
	now := time.Date(2026, 3, 18, 10, 0, 0, 0, time.UTC)
	day := now.Format(time.DateOnly)
	z := -1.
	bank := &health.EnergyBank{LoadInputs: &health.EnergyLoadInputs{Date: day, HRVZ: &z}, Stress: 50, SnapshotComponents: map[string]float64{"sustained_hr_load_z": 0}}
	b := &health.BriefingResponse{Date: day, EnergyBank: bank}
	hours := []loadHour{
		{Hour: now.AddDate(0, 0, -1), CoverageOK: true, Median5minMinHR: 99},
		{Hour: now, CoverageOK: true, Median5minMinHR: 65},
		{Hour: now.Add(time.Hour), Median5minMinHR: 88},
		{Hour: now.Add(2 * time.Hour), CoverageOK: true, Median5minMinHR: 72},
	}
	last := func() explain.ExplanationBlock {
		p := presentLoadPanels(b, hours, "en")[0]
		return p.Blocks[len(p.Blocks)-1]
	}
	if h := last(); h.Type != explain.BlockFacts || len(h.Items) != 2 || h.Items[0].Text != "65 bpm" || h.Items[1].Label != "12:00" {
		t.Fatalf("unexpected pulse %+v", h)
	}
	for _, flag := range []string{"data_accruing", "stale_stress"} {
		bank.Flags = []string{flag}
		if last().Type != explain.BlockNotes {
			t.Fatal("coverage gate ignored")
		}
	}
}
