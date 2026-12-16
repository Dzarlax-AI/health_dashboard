package screens

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	api "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// EnergyInput contains the finished screen briefing (including the published
// bank) and ascending, nullable history for the selected calendar window.
type EnergyInput struct {
	Briefing *health.BriefingResponse
	// Signals are the latest grid day signals (load and day stress with their
	// own date). nil: no load block.
	Signals     *health.DaySignals
	History     []storage.EnergyHistoryDay
	Lang        string
	WindowEnd   string // tenant-local date, including when the profile has no briefing yet
	Catalog     int
	Days        int
	GeneratedAt time.Time
}

func BuildEnergy(in EnergyInput) api.ScreenView {
	tx := newTexts(dbtmetrics.Presentation(), api.ScreenKeyEnergy, supportedLang(in.Lang))
	days := strconv.Itoa(in.Days)
	view := api.ScreenView{
		Key: api.ScreenKeyEnergy, Enabled: true, Lang: tx.lang, Title: tx.text("title"),
		GeneratedAt: in.GeneratedAt.UTC().Format(time.RFC3339),
		Catalog:     in.Catalog, Params: map[string]string{"days": days},
		Range: &api.ScreenRange{Param: "days", Options: []int{7, 14, 30}, Selected: in.Days},
	}
	b := in.Briefing
	if b == nil {
		b = &health.BriefingResponse{}
	}
	bank := b.DisplayEnergyBank()
	view.Hero = energyHero(tx, b)
	view.Date = view.Hero.AsOf
	if view.Date == "" {
		view.Date = in.WindowEnd
	}
	slot := api.ScreenBlock{ID: "energy.insight", Type: api.ScreenBlockInsightSlot, InsightSlot: &api.ScreenInsightSlot{Slot: "energy"}}
	if bank != nil {
		card := func(key, icon string, value int) api.ScreenValueCard {
			return api.ScreenValueCard{Title: tx.text(key), Icon: icon, ValueText: formatNumber(float64(value), 0, tx.lang)}
		}
		var items []api.ScreenValueCard
		if bank.MorningLevel != nil {
			items = append(items, card("morning", "energy", *bank.MorningLevel))
		}
		items = append(items, card("drain", "bolt", bank.DrainSoFar))
		view.Blocks = append(view.Blocks, api.ScreenBlock{ID: "energy.balance", Type: api.ScreenBlockValueCards, AsOf: view.Date, ValueCards: &api.ScreenValueCards{Items: items}}, slot)
		if bank.VerdictLabel != "" || bank.VerdictReason != "" {
			title, body := bank.VerdictLabel, bank.VerdictReason
			if title == "" {
				title, body = body, ""
			}
			view.Blocks = append(view.Blocks, api.ScreenBlock{ID: "energy.verdict", Type: api.ScreenBlockCallout, Callout: &api.ScreenCallout{Title: title, Body: body}})
		}
		if load := energyLoadBlock(tx, in.Signals); load != nil {
			view.Blocks = append(view.Blocks, *load)
		}
	} else if load := energyLoadBlock(tx, in.Signals); load != nil {
		view.Blocks = append(view.Blocks, *load)
	}
	view.Blocks = append(view.Blocks, energyHistoryBlocks(tx, days, in.History, in.Catalog)...)
	if bank == nil {
		view.Blocks = append(view.Blocks, slot)
	} else if len(bank.FlagDetails) > 0 {
		rows := make([]api.ScreenListRow, 0, len(bank.FlagDetails))
		for _, flag := range bank.FlagDetails {
			rows = append(rows, api.ScreenListRow{Title: flag.Label, Subtitle: flag.Description})
		}
		view.Blocks = append(view.Blocks, api.ScreenBlock{ID: "energy.flags", Type: api.ScreenBlockList, List: &api.ScreenList{Rows: rows}})
	}
	return view
}

func energyHero(tx texts, b *health.BriefingResponse) *api.ScreenBlock {
	ring := &api.ScreenRing{ValueText: "—", Caption: tx.text("unavailable")}
	hero := &api.ScreenBlock{ID: "energy.hero", Type: api.ScreenBlockRing, AsOf: b.Date, Ring: ring}
	var value float64
	if bank := b.DisplayEnergyBank(); bank != nil {
		value = float64(bank.Current)
		if bank.ValueDate != "" {
			hero.AsOf = bank.ValueDate
		}
		if bank.ExplanationKey != "" {
			hero.Action = &api.ScreenAction{Kind: api.ScreenActionOpenExplanation, Key: bank.ExplanationKey, Date: b.Date, Label: tx.text("why")}
		}
	} else if latest := b.EnergyLatest; latest != nil {
		value, hero.AsOf = latest.Value, latest.Date
	} else {
		return hero
	}
	fraction := min(1, max(0, value/100))
	ring.ValueText, ring.Fraction, ring.Caption = formatNumber(math.Round(value), 0, tx.lang), &fraction, tx.text("current")
	return hero
}

func energyHistoryBlocks(tx texts, days string, history []storage.EnergyHistoryDay, catalog int) []api.ScreenBlock {
	chart := &api.ScreenChartBar{
		Unit:               api.ScreenUnitScore,
		Series:             []api.ScreenValueSeries{{ID: "energy", Label: tx.text("title"), ColorToken: "energy"}},
		Points:             make([]api.ScreenValuePoint, 0, len(history)),
		AccessibilityLabel: tx.text("details"),
	}
	var low, high float64
	for _, day := range history {
		point := api.ScreenValuePoint{Date: day.Date, Values: map[string]float64{}}
		if day.CurrentEOD != nil {
			value := float64(*day.CurrentEOD)
			point.Values["energy"] = value
			point.Text = formatNumber(value, 0, tx.lang)
			low, high = min(low, value), max(high, value)
		}
		if day.Capacity != nil {
			high = max(high, float64(*day.Capacity))
		}
		chart.Points = append(chart.Points, point)
	}
	high = max(high, low+1)
	chart.Axis = &api.ScreenAxis{Min: &low, Max: &high}
	blocks := []api.ScreenBlock{{ID: "energy.history", Type: api.ScreenBlockChartBar, Title: tx.fill("history", "days", days), ChartBar: chart}}
	if catalog >= api.ScreenCatalogV3 {
		var rows []api.ScreenListRow
		for _, point := range slices.Backward(chart.Points) {
			if point.Text != "" {
				rows = append(rows, api.ScreenListRow{Title: formatDayMonth(point.Date, tx.lang), ValueText: point.Text})
			}
		}
		if len(rows) > 0 {
			blocks = append(blocks, api.ScreenBlock{ID: "energy.details", Type: api.ScreenBlockList, Title: tx.text("details"), List: &api.ScreenList{Rows: rows, Collapsed: true}})
		}
	}
	if len(history) == 0 {
		chart.Caption = tx.text("history_empty")
	}
	return blocks
}

// energyLoadBlock builds the energy.load cards from grid day signals. Card ids
// stay "strain" (load) and "stress" (day stress) for the released catalogs.
// A number is shown only when it exists: a missing load drops its card and a
// day stress without an index shows the state in words, never 0.
func energyLoadBlock(tx texts, s *health.DaySignals) *api.ScreenBlock {
	if s == nil || s.Date == "" {
		return nil
	}
	var items []api.ScreenValueCard
	switch {
	case s.LoadPct != nil:
		items = append(items, api.ScreenValueCard{Title: tx.text("strain"), Icon: "activity", ValueText: formatNumber(math.Round(*s.LoadPct), 0, tx.lang), AsOf: s.Date})
	case s.LoadF4 != nil:
		items = append(items, api.ScreenValueCard{Title: tx.text("strain"), Icon: "activity", ValueText: formatNumber(float64(*s.LoadF4), 0, tx.lang), AsOf: s.Date})
	}
	stress := api.ScreenValueCard{Title: gridText(tx, "day_stress"), Icon: "waveform", AsOf: s.Date}
	switch s.StressState {
	case storage.StressStateIndex:
		if s.DayStress != nil {
			stress.ValueText = formatNumber(math.Round(*s.DayStress), 0, tx.lang)
			if s.StressElevated {
				stress.Subtitle = gridText(tx, "stress_elevated")
			}
		}
	case storage.StressStateAccruing:
		if s.AsOfHour != nil {
			stress.ValueText = strings.ReplaceAll(gridText(tx, "stress_accruing"), "{hour}", fmt.Sprintf("%02d:00", (*s.AsOfHour+1)%24))
		} else {
			stress.ValueText = gridText(tx, "stress_accruing_short")
		}
	case storage.StressStatePreliminary, storage.StressStateColdBaseline, storage.StressStateInsufficient, storage.StressStateMissingSteps, storage.StressStateNone:
		stress.ValueText = gridText(tx, "stress_"+s.StressState)
	}
	if stress.ValueText != "" {
		items = append(items, stress)
	}
	if len(items) == 0 {
		return nil
	}
	return &api.ScreenBlock{ID: "energy.load", Type: api.ScreenBlockValueCards, AsOf: s.Date, ValueCards: &api.ScreenValueCards{Items: items}}
}

// gridText reads a phase 4 screen text from the catalog. Until the catalog
// carries the key, the built-in wording below is used; the catalog wins.
func gridText(tx texts, key string) string {
	if s := tx.text(key); s != "" {
		return s
	}
	return gridTextFallback[key][tx.lang]
}

var gridTextFallback = map[string]map[string]string{
	"day_stress":            {"ru": "Дневной стресс", "en": "Daytime stress", "sr": "Dnevni stres"},
	"stress_elevated":       {"ru": "Выше обычного", "en": "Above usual", "sr": "Iznad uobičajenog"},
	"stress_accruing":       {"ru": "копится, к {hour}", "en": "building up, by {hour}", "sr": "skuplja se, do {hour}"},
	"stress_accruing_short": {"ru": "копится", "en": "building up", "sr": "skuplja se"},
	"stress_preliminary":    {"ru": "предварительно", "en": "preliminary", "sr": "okvirno"},
	"stress_cold_baseline":  {"ru": "копим твой привычный уровень", "en": "learning your usual level", "sr": "učimo tvoj uobičajeni nivo"},
	"stress_insufficient":   {"ru": "мало часов покоя", "en": "too few resting hours", "sr": "premalo sati mirovanja"},
	"stress_missing_steps":  {"ru": "не хватает данных о шагах", "en": "steps are missing", "sr": "nedostaju koraci"},
	"stress_none":           {"ru": "пока не оценивается", "en": "not rated yet", "sr": "još se ne procenjuje"},
}
