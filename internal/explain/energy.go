package explain

import (
	"slices"

	"health-receiver/internal/health"
)

// energyFlagOrder is the order of plain notes for the energy flags. Flags the
// list does not know (backfill and internal bookkeeping) stay silent.
var energyFlagOrder = []string{
	"imputed_sleep", "imputed_activity", "data_accruing", "stale_stress", "calibration_warmup",
	"illness_signature", "recovery_debt", "acute_stress", "sustained_load",
}

// energyBarScale is the contribution (energy points) that fills half of a
// signed bar. It is presentation geometry, not part of the formula.
const energyBarScale = 50.0

// energyVerdictState maps the existing action verdict to the catalog state.
func energyVerdictState(verdict string) (state, action, tone string) {
	switch verdict {
	case "push_hard":
		return stateHigher, "keep_intensity", TonePositive
	case "active_recovery":
		return stateLower, "walk_15", ToneWarning
	case "rest":
		return stateLower, "rest_day", ToneWarning
	}
	return stateUsual, "none", ToneNeutral
}

// energySummary builds the level 1 block from the stored verdict.
func energySummary(t Texts, e health.EnergyExplanation) ExplanationBlock {
	if e.Status == health.EnergyExplanationNoData || e.Bank == nil {
		return summaryBlock(t.Get("presentation.phrase.no_data"), "", ToneInfo)
	}
	state, action, tone := energyVerdictState(e.ActionVerdict)
	text := t.Get("presentation.so_what.energy." + state)
	if e.Status == health.EnergyExplanationEstimated {
		text += " " + t.Get("summary.energy_estimated")
		if tone == TonePositive {
			tone = ToneNeutral
		}
	}
	return summaryBlock(text, t.actionText(action), tone)
}

// PresentEnergy renders the Energy bank explanation. Every number shown is a
// field of e, only formatted.
func PresentEnergy(e health.EnergyExplanation, cat Catalog, lang string) ExplanationView {
	t := NewTexts(cat, lang)
	whole := t.Int
	view := ExplanationView{
		Key: KeyEnergy, Date: e.Date, RuleVersion: EnergyRuleVersion, Lang: t.Lang(),
		Title: t.Get("presentation.name.energy"), Value: ExplanationValue{Text: "—"}, Status: e.Status, Blocks: []ExplanationBlock{},
	}
	view.Blocks = append(view.Blocks, energySummary(t, e))
	if e.Status == health.EnergyExplanationNoData || e.Bank == nil {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockNotes, Level: LevelFactors, Items: []ExplanationItem{
			{Text: t.Get("energy.status_no_data"), Tone: ToneWarning},
		}})
		return view
	}
	view.Title = t.Fill("energy.title", map[string]string{"n": whole(*e.Bank)})
	view.Value = ExplanationValue{Text: whole(*e.Bank), Band: e.Band}

	// level 3: the energy after sleep, what was used, what is left. Shown only
	// when the stored numbers add up (the stored capacity stops at 100).
	if e.Capacity != nil && e.DrainSoFar != nil && *e.Capacity-*e.DrainSoFar == *e.Bank {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockEquation, Level: LevelDetails, Terms: []ExplanationTerm{
			{Label: t.Get("energy.equation_capacity"), Text: whole(*e.Capacity)},
			{Label: t.Get("energy.equation_drain"), Text: t.Num(-float64(*e.DrainSoFar), 0, true), Tone: ToneNegative},
			{Label: t.Get("energy.equation_result"), Text: whole(*e.Bank), Result: true},
		}})
	}

	// level 2: where the energy went.
	var items []ExplanationItem
	if e.RestoreDelta != nil {
		items = append(items, ExplanationItem{
			Label: t.Get("energy.restore"), Text: t.Num(float64(*e.RestoreDelta), 0, true),
			Value: ptr(float64(*e.RestoreDelta)), Tone: toneOf(float64(*e.RestoreDelta)),
		})
	}
	if e.DrainSoFar != nil {
		d := -float64(*e.DrainSoFar)
		items = append(items, ExplanationItem{Label: t.Get("energy.drain"), Text: t.Num(d, 0, true), Value: ptr(d), Tone: toneOf(d)})
	}
	if len(items) > 0 {
		view.Blocks = append(view.Blocks, ExplanationBlock{
			Type: BlockContributions, Level: LevelFactors, Title: t.Get("energy.contributions"), Scale: energyBarScale, Items: items,
		})
	}
	if e.VerdictReason != "" {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockText, Level: LevelFactors, Title: t.Get("energy.reason"), Text: e.VerdictReason})
	}

	var notes []ExplanationItem
	for _, f := range energyFlagOrder {
		if slices.Contains(e.Flags, f) && t.Has("energy.flag_"+f) {
			tone := ToneInfo
			if f == "illness_signature" {
				tone = ToneWarning
			}
			notes = append(notes, ExplanationItem{Text: t.Get("energy.flag_" + f), Tone: tone})
		}
	}
	if len(notes) > 0 {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockNotes, Level: LevelFactors, Title: t.Get("energy.notes"), Tone: ToneInfo, Items: notes})
	}

	// level 3: the inputs of the formula as stored.
	var facts []ExplanationItem
	if e.SleepHours != nil {
		facts = append(facts, ExplanationItem{Label: t.Get("energy.fact_sleep"), Text: t.Num(*e.SleepHours, 1, false) + " " + t.Get("sleep.unit_h")})
	}
	if e.SleepQualityFactor != nil {
		facts = append(facts, ExplanationItem{Label: t.Get("energy.fact_sleep_quality"), Text: t.Num(*e.SleepQualityFactor, 2, false)})
	}
	if e.ActiveKcal != nil {
		facts = append(facts, ExplanationItem{Label: t.Get("energy.fact_active"), Text: t.Num(*e.ActiveKcal, 0, false) + " " + t.Get("energy.unit_kcal")})
	}
	if e.HeartLoad != nil {
		facts = append(facts, ExplanationItem{Label: t.Get("energy.fact_heart_load"), Text: t.Num(*e.HeartLoad, 1, false)})
	}
	if e.HRVZ != nil {
		facts = append(facts, ExplanationItem{Label: t.Get("energy.fact_hrv_z"), Text: t.Fill("readiness.z_detail", map[string]string{"z": t.Num(*e.HRVZ, 1, true)})})
	}
	if len(facts) > 0 {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockFacts, Level: LevelDetails, Items: facts})
	}
	return view
}
