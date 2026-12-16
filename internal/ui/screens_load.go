package ui

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// The overnight index comes from energy_legacy_v1. Awake heart rate is
// separate context. It cannot explain or replace either published index.
func loadPanels(ctx context.Context, db *storage.DB, b *health.BriefingResponse, lang string) []explain.ExplanationView {
	var hours []loadHour
	if bank := loadBank(b); db != nil && bank != nil && showDayPulse(bank) && (bank.LoadInputs.HRVZ != nil || bank.LoadInputs.RHRZ != nil) {
		tz := db.GetNotifyConfigContext(ctx, storage.NotifyConfig{}).Timezone
		if loc, err := time.LoadLocation(tz); tz != "" && err == nil {
			if series, ok, err := db.HourlyHRSeriesForAwakeWindowContext(ctx, b.Date, loc); err == nil && ok {
				hours = series
			}
		}
	}
	return presentLoadPanels(b, hours, lang)
}

type loadHour = storage.HourlyHRStat

func loadBank(b *health.BriefingResponse) *health.EnergyBank {
	bank := b.DisplayEnergyBank()
	if bank == nil || bank.LoadInputs == nil || bank.LoadInputs.Date != b.Date || (bank.ValueDate != "" && bank.ValueDate != b.Date) || slices.Contains(bank.Flags, "missing_sleep_input") {
		return nil
	}
	if _, err := time.Parse(time.DateOnly, b.Date); err != nil {
		return nil
	}
	return bank
}

func showDayPulse(bank *health.EnergyBank) bool {
	load, ok := bank.SnapshotComponents["sustained_hr_load_z"]
	return ok && load >= 0 && !math.IsInf(load, 0) && !slices.Contains(bank.Flags, "data_accruing") && !slices.Contains(bank.Flags, "stale_stress")
}

func presentLoadPanels(b *health.BriefingResponse, hours []loadHour, lang string) []explain.ExplanationView {
	bank := loadBank(b)
	if bank == nil {
		return nil
	}
	in := bank.LoadInputs
	tr := func(en, ru, sr string) string {
		switch lang {
		case "ru":
			return ru
		case "sr":
			return sr
		}
		return en
	}
	var panels []explain.ExplanationView
	panel := func(key, title string, score int, summary, heading string, facts []explain.ExplanationItem) *explain.ExplanationView {
		// One available channel can support a positive result. A partial zero
		// cannot distinguish missing coverage from a genuinely low index.
		if score < 0 || score > 100 || len(facts) == 0 || (score == 0 && len(facts) < 2) {
			return nil
		}
		v := explain.ExplanationView{Key: key, Title: title, Date: b.Date, Lang: lang, RuleVersion: "energy_legacy_v1_f4", Status: "calculated", Value: explain.ExplanationValue{Text: fmt.Sprintf("%d / 100", score)},
			Blocks: []explain.ExplanationBlock{
				{Type: explain.BlockSummary, Level: explain.LevelSummary, Text: summary},
				{Type: explain.BlockFacts, Level: explain.LevelFactors, Title: heading, Items: facts},
			}}
		if len(facts) == 1 {
			v.Status = "partial"
			v.Blocks = append(v.Blocks, explain.ExplanationBlock{Type: explain.BlockNotes, Level: explain.LevelFactors, Items: []explain.ExplanationItem{{Text: tr("Only one measure has enough data for comparison.", "Пока можно сравнить только один показатель.", "Za sada ima dovoljno podataka za poređenje samo jednog pokazatelja.")}}})
		}
		panels = append(panels, v)
		return &panels[len(panels)-1]
	}
	var activity []explain.ExplanationItem
	addActivity := func(label string, value, usual float64) {
		if !(value > 0 && usual > 1) || math.IsInf(value, 0) || math.IsInf(usual, 0) {
			return
		}
		format := func(x float64) string {
			if x < 1 {
				return "<1"
			}
			return fmt.Sprintf("%.0f", x)
		}
		activity = append(activity, explain.ExplanationItem{Label: label, Text: format(value), Detail: tr("Daily average ", "В среднем за день ", "Dnevni prosek ") + format(usual)})
	}
	addActivity(tr("Steps", "Шаги", "Koraci"), in.Steps, in.UsualSteps)
	addActivity(tr("Active energy, kcal", "Активность, ккал", "Aktivna energija, kcal"), in.Kcal, in.UsualKcal)
	panel("strain", tr("Physical strain", "Физическая нагрузка", "Fizičko opterećenje"), bank.Strain,
		tr("This index compares your activity so far with a typical full day.", "Сравниваем сегодняшнюю активность с тем, сколько движения обычно набирается за целый день.", "Indeks poredi dosadašnju aktivnost sa tvojim uobičajenim celim danom."),
		tr("Today and the daily average over the past 28 days", "Сегодня и в среднем за предыдущие 28 дней", "Danas i dnevni prosek u prethodnih 28 dana"), activity)

	var night []explain.ExplanationItem
	addNight := func(label string, z *float64, higherRaises bool) {
		if z == nil || math.IsNaN(*z) || math.IsInf(*z, 0) {
			return
		}
		status := tr("At your average", "На уровне среднего", "Na nivou proseka")
		if *z < 0 {
			status = tr("Below your average", "Ниже среднего", "Ispod proseka")
		} else if *z > 0 {
			status = tr("Above your average", "Выше среднего", "Iznad proseka")
		}
		detail := tr("Does not raise the index", "Не повышает индекс", "Ne povećava indeks")
		if (higherRaises && *z > 0) || (!higherRaises && *z < 0) {
			detail = tr("Raises the index", "Повышает индекс", "Povećava indeks")
		}
		night = append(night, explain.ExplanationItem{Label: label, Text: status, Detail: detail})
	}
	if !bank.HRVZAbsent {
		addNight(tr("Heart rate variability", "Вариабельность пульса", "Varijabilnost pulsa"), in.HRVZ, false)
	}
	addNight(tr("Heart rate", "Пульс", "Puls"), in.RHRZ, true)
	stress := panel("stress", tr("Overnight stress", "Стресс по данным ночи", "Stres tokom noći"), bank.Stress,
		tr("A higher heart rate or lower heart rate variability during sleep raises this index. It cannot tell how you felt today.", "Индекс растёт, когда во сне пульс выше обычного или его вариабельность ниже. О переживаниях за день по нему судить нельзя.", "Indeks raste kad je puls tokom sna viši nego obično ili je njegova varijabilnost niža. Ne govori kako se danas osećaš."),
		tr("Compared with your other nights", "В сравнении с твоими прошлыми ночами", "U odnosu na tvoje prethodne noći"), night)
	if stress == nil {
		return panels
	}
	if showDayPulse(bank) {
		var pulse []explain.ExplanationItem
		for _, h := range hours {
			if !h.CoverageOK || h.Hour.Format(time.DateOnly) != b.Date || !(h.Median5minMinHR >= 1) || math.IsInf(h.Median5minMinHR, 0) {
				continue
			}
			pulse = append(pulse, explain.ExplanationItem{Label: h.Hour.Format("15:04"), Text: fmt.Sprintf("%.0f %s", h.Median5minMinHR, tr("bpm", "уд/мин", "otk/min"))})
		}
		if len(pulse) > 1 {
			stress.Blocks = append(stress.Blocks, explain.ExplanationBlock{Type: explain.BlockFacts, Level: explain.LevelDetails, Title: tr("Daytime pulse by hour, separate from the index", "Дневной пульс по часам, отдельно от индекса", "Dnevni puls po satima, odvojeno od indeksa"), Items: pulse})
		}
	} else if slices.Contains(bank.Flags, "data_accruing") || slices.Contains(bank.Flags, "stale_stress") {
		stress.Blocks = append(stress.Blocks, explain.ExplanationBlock{Type: explain.BlockNotes, Level: explain.LevelFactors, Items: []explain.ExplanationItem{{Text: tr("There are too few daytime heart rate readings to assess sustained strain.", "Дневных замеров пульса пока мало, чтобы оценить длительную нагрузку на сердце.", "Još nema dovoljno dnevnih merenja pulsa za procenu dugotrajnog opterećenja srca.")}}})
	}
	return panels
}

// Keep older catalogs intact. v9 never shows an unsupported legacy zero.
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
			return !slices.ContainsFunc(panels, func(p explain.ExplanationView) bool {
				return p.Date == block.AsOf && ((p.Key == "strain" && card.Icon == "activity") || (p.Key == "stress" && card.Icon == "waveform"))
			})
		})
		if len(block.ValueCards.Items) == 0 {
			view.Blocks = slices.Delete(view.Blocks, i, i+1)
		}
		return
	}
}
