package screens

import (
	"math"
	"slices"
	"strconv"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	api "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// EnergyInput contains the finished screen briefing (including the published
// bank) and ascending, nullable history for the selected calendar window.
type EnergyInput struct {
	Briefing    *health.BriefingResponse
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
		load := []api.ScreenValueCard{card("strain", "activity", bank.Strain), card("stress", "waveform", bank.Stress)}
		view.Blocks = append(view.Blocks, api.ScreenBlock{
			ID: "energy.load", Type: api.ScreenBlockValueCards, AsOf: b.Date, ValueCards: &api.ScreenValueCards{Items: load},
		})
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
