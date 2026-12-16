package ui

import (
	"fmt"
	"math"
	"slices"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// Load and day stress come from the unified grid (phase 4). The panels do not
// depend on today's live bank or its explanation: each is stamped with the date
// of its own signal (the latest day that has one).
const (
	loadRuleVersion   = "grid_load_v1"
	stressRuleVersion = "grid_rule_3"
)

func presentLoadPanels(sig *health.DaySignals, lang string) []explain.ExplanationView {
	if sig == nil || sig.Date == "" {
		return nil
	}
	tr := func(en, ru, sr string) string {
		switch lang {
		case "ru":
			return ru
		case "sr":
			return sr
		}
		return en
	}
	num := func(v float64) string { return fmt.Sprintf("%.0f", math.Round(v)) }
	asOf := func() []explain.ExplanationItem {
		if sig.AsOfHour == nil {
			return nil
		}
		return []explain.ExplanationItem{{Label: tr("Data until", "Данные до", "Podaci do"), Text: fmt.Sprintf("%02d:00", (*sig.AsOfHour+1)%24)}}
	}
	var panels []explain.ExplanationView

	// Load: percent of a usual day (not capped), else the legacy 0..100 index.
	var loadText string
	switch {
	case sig.LoadPct != nil && !math.IsNaN(*sig.LoadPct) && !math.IsInf(*sig.LoadPct, 0) && *sig.LoadPct >= 0:
		loadText = num(*sig.LoadPct) + " %"
	case sig.LoadF4 != nil && *sig.LoadF4 >= 0:
		loadText = fmt.Sprintf("%d / 100", *sig.LoadF4)
	}
	if loadText != "" {
		facts := append([]explain.ExplanationItem{{Label: tr("Load so far", "Нагрузка на сейчас", "Opterećenje do sada"), Text: loadText}}, asOf()...)
		panels = append(panels, explain.ExplanationView{Key: "strain", Title: tr("Load", "Нагрузка", "Opterećenje"), Date: sig.Date, Lang: lang, RuleVersion: loadRuleVersion, Status: "calculated",
			Value: explain.ExplanationValue{Text: loadText},
			Blocks: []explain.ExplanationBlock{
				{Type: explain.BlockSummary, Level: explain.LevelSummary, Text: tr("Steps and active energy so far, compared with your usual day. 100 % is a usual day.", "Шаги и активность за день на сейчас в сравнении с твоим обычным днём. 100 % — обычный день.", "Koraci i aktivnost do sada u poređenju sa tvojim uobičajenim danom. 100 % je uobičajen dan.")},
				{Type: explain.BlockFacts, Level: explain.LevelFactors, Title: tr("Today", "Сегодня", "Danas"), Items: facts},
			}})
		if !sig.Partial {
			panels[len(panels)-1].Blocks[1].Title = tr("The whole day", "За весь день", "Ceo dan")
		}
	}

	// Day stress: the rest index when it exists, else the state in words.
	stress := explain.ExplanationView{Key: "stress", Title: tr("Daytime stress", "Дневной стресс", "Dnevni stres"), Date: sig.Date, Lang: lang, RuleVersion: stressRuleVersion}
	summary := tr("How many of your resting hours today had a heart rate above your usual rest. It says nothing about how you felt.", "Сколько твоих часов покоя за день пульс был выше обычного для покоя. По нему нельзя судить, как ты себя чувствовал.", "Koliko je tvojih sati mirovanja danas puls bio viši od uobičajenog. Ne govori kako si se osećao.")
	var facts []explain.ExplanationItem
	if sig.RestHours != nil {
		facts = append(facts, explain.ExplanationItem{Label: tr("Resting hours", "Часов покоя", "Sati mirovanja"), Text: fmt.Sprintf("%d", *sig.RestHours)})
	}
	facts = append(facts, asOf()...)
	if sig.StressState == storage.StressStateIndex && sig.DayStress != nil {
		stress.Status = "calculated"
		stress.Value = explain.ExplanationValue{Text: num(*sig.DayStress) + " / 100"}
		if sig.StressElevated {
			facts = append(facts, explain.ExplanationItem{Label: tr("Compared with usual", "В сравнении с обычным", "U poređenju sa uobičajenim"), Text: tr("Above usual", "Выше обычного", "Iznad uobičajenog")})
		}
	} else {
		stress.Status = "partial"
		reason := map[string][3]string{
			storage.StressStatePreliminary:  {"preliminary: fewer than 4 resting hours so far", "предварительно: пока меньше 4 часов покоя", "okvirno: za sada manje od 4 sata mirovanja"},
			storage.StressStateAccruing:     {"building up: not enough resting hours yet", "копится: часов покоя пока мало", "skuplja se: sati mirovanja je još malo"},
			storage.StressStateColdBaseline: {"we are still learning your usual resting level", "мы ещё копим твой привычный уровень покоя", "još učimo tvoj uobičajeni nivo mirovanja"},
			storage.StressStateInsufficient: {"too few resting hours that day", "в тот день было мало часов покоя", "tog dana je bilo premalo sati mirovanja"},
			storage.StressStateMissingSteps: {"steps are missing, so resting hours cannot be told apart", "не хватает данных о шагах, часы покоя не отличить", "nedostaju koraci, sati mirovanja se ne mogu odvojiti"},
		}[sig.StressState]
		text := tr(reason[0], reason[1], reason[2])
		if text == "" {
			text = tr("not rated yet", "пока не оценивается", "još se ne procenjuje")
		}
		stress.Value = explain.ExplanationValue{Text: text}
	}
	stress.Blocks = []explain.ExplanationBlock{{Type: explain.BlockSummary, Level: explain.LevelSummary, Text: summary}}
	if len(facts) > 0 {
		stress.Blocks = append(stress.Blocks, explain.ExplanationBlock{Type: explain.BlockFacts, Level: explain.LevelFactors, Title: tr("Basis", "На чём основано", "Osnova"), Items: facts})
	}
	panels = append(panels, stress)
	return panels
}

// Keep older catalogs intact. v9 never shows a card without its panel; the
// match is by key and by the card's own date.
func filterLoadCards(view *clientapi.ScreenView, panels []explain.ExplanationView) {
	if view == nil || view.Catalog < clientapi.ScreenCatalogV9 {
		return
	}
	for i := range view.Blocks {
		block := &view.Blocks[i]
		if block.ID != "energy.load" || block.ValueCards == nil {
			continue
		}
		block.ValueCards.Items = slices.DeleteFunc(block.ValueCards.Items, func(card clientapi.ScreenValueCard) bool {
			date := card.AsOf
			if date == "" {
				date = block.AsOf
			}
			return !slices.ContainsFunc(panels, func(p explain.ExplanationView) bool {
				return p.Date == date && ((p.Key == "strain" && card.Icon == "activity") || (p.Key == "stress" && card.Icon == "waveform"))
			})
		})
		if len(block.ValueCards.Items) == 0 {
			view.Blocks = slices.Delete(view.Blocks, i, i+1)
		}
		return
	}
}
