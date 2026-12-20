package explain

import (
	"slices"

	"health-receiver/internal/health"
)

// energyFlagOrder is the order of plain notes for the energy flags. Flags the
// list does not know (backfill and internal bookkeeping) stay silent.
var energyFlagOrder = []string{
	"imputed_sleep", "missing_sleep_input", "efficiency_unknown", "duration_only", "imputed_activity", "data_accruing", "stale_stress", "calibration_warmup",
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

// energyLevelState maps the display band of the bank to the catalog state.
// The band is the one the dashboard already shows for the same number.
func energyLevelState(band string) string {
	switch band {
	case "good":
		return stateHigher
	case "medium":
		return stateUsual
	case "low", "critical":
		return stateLower
	}
	return ""
}

// energySummary builds the level 1 block. The sentence about how much energy
// is left follows the bank itself; the advice follows the stored verdict. A
// verdict can be more careful than the bank (a low HRV or a possible illness
// holds the day back while the bank is high), and then the text says so
// without claiming that energy is low. The reason is the level 2 block "Why this advice"; the summary stays within its word limit.
func energySummary(t Texts, e health.EnergyExplanation) ExplanationBlock {
	if e.Status == health.EnergyExplanationNoData || e.Bank == nil {
		return summaryBlock(t.Get("presentation.phrase.no_data"), "", ToneInfo)
	}
	if e.FactsOnly {
		text := t.Get("energy.equation_result") + " · " + t.Int(*e.Bank) + "/100"
		if e.Status == health.EnergyExplanationEstimated {
			text += " " + t.Get("summary.energy_estimated")
		}
		return summaryBlock(text, "", ToneNeutral)
	}
	if e.ActionVerdict == health.InsufficientData {
		return summaryBlock(e.VerdictReason, "", ToneInfo)
	}
	verdictState, action, tone := energyVerdictState(e.ActionVerdict)
	level := energyLevelState(e.Band)
	if level == "" {
		level = verdictState
	}
	var text string
	switch {
	case verdictState == stateLower && level == stateHigher:
		text = t.Get("summary.energy_good_but_easy")
	case verdictState == stateLower && level == stateUsual:
		text = t.Get("summary.energy_medium_but_easy")
	case level == stateLower:
		// Low energy is low whatever the verdict says.
		text = t.Get("presentation.so_what.energy." + stateLower)
		if verdictState != stateLower {
			tone, action = ToneWarning, ""
		}
	case level == stateHigher && verdictState != stateHigher:
		// Plenty of energy, but the verdict does not ask for a harder day.
		text = t.Get("presentation.so_what.energy." + stateUsual)
	case level == stateUsual && verdictState == stateHigher:
		text = t.Get("presentation.so_what.energy." + stateUsual)
		tone, action = ToneNeutral, "none"
	default:
		text = t.Get("presentation.so_what.energy." + level)
	}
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
	return presentEnergy(e, cat, lang, nil)
}
func presentEnergy(e health.EnergyExplanation, cat Catalog, lang string, flags []health.FlagDetail) ExplanationView {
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
	if !e.FactsOnly && e.VerdictReason != "" && e.ActionVerdict != health.InsufficientData {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockText, Level: LevelFactors, Title: t.Get("energy.reason"), Text: e.VerdictReason})
	}

	var notes []ExplanationItem
	for _, f := range energyFlagOrder {
		if slices.Contains(e.Flags, f) && t.Has("energy.flag_"+f) {
			text := t.Get("energy.flag_" + f)
			if f == "data_accruing" {
				for _, detail := range flags {
					if detail.Key == f && detail.Description != "" {
						text = detail.Description
						break
					}
				}
			}
			if f == "missing_sleep_input" && e.ValueDate != "" {
				// A held day shows the last value together with its date.
				text = t.Fill("energy.flag_missing_sleep_input_dated", map[string]string{"date": e.ValueDate})
			}
			tone := ToneInfo
			if f == "illness_signature" {
				tone = ToneWarning
			}
			notes = append(notes, ExplanationItem{Text: text, Tone: tone})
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
	view.Blocks = append(view.Blocks, scaleNote(energyScaleText(t, e)))
	return view
}

// scaleNote is the short "what the scale means" line shown after the summary.
func scaleNote(text string) ExplanationBlock {
	return ExplanationBlock{Type: BlockNotes, Level: LevelFactors, Tone: ToneInfo, Items: []ExplanationItem{{Text: text, Tone: ToneInfo}}}
}

// energyScaleText states the 0-100 scale and, when the stored numbers allow,
// how the morning level came about. The morning level and what sleep added
// are shown only when the snapshot recorded the morning level itself
// (MorningRecorded); what was left from yesterday is Capacity - RestoreDelta,
// so the two add up to Capacity. What was used since morning is the stored,
// nonnegative DrainSoFar. A missing input drops its sentence instead of being
// estimated.
func energyScaleText(t Texts, e health.EnergyExplanation) string {
	text := t.Get("energy.scale")
	if e.Capacity != nil && e.MorningRecorded {
		capacity := *e.Capacity
		vals := map[string]string{"cap": t.Int(capacity)}
		if e.RestoreDelta != nil && *e.RestoreDelta >= 0 && capacity-*e.RestoreDelta >= 0 {
			vals["add"], vals["prev"] = t.Int(*e.RestoreDelta), t.Int(capacity-*e.RestoreDelta)
			text += " " + t.Fill("energy.morning_split", vals)
		} else {
			text += " " + t.Fill("energy.morning_only", vals)
		}
	}
	if e.DrainSoFar != nil && *e.DrainSoFar >= 0 {
		text += " " + t.Fill("energy.spent", map[string]string{"spent": t.Int(*e.DrainSoFar)})
	}
	return text
}

// PresentScreenEnergy extends the same detail sheet with addressable groups.
func PresentScreenEnergy(e health.EnergyExplanation, bank *health.EnergyBank, cat Catalog, lang string) ExplanationView {
	pending := slices.Contains(bank.Flags, "activity_pending")
	if pending {
		e.DrainSoFar = nil
		e.ActiveKcal = nil
	}
	v := presentEnergy(e, cat, lang, bank.FlagDetails)
	t := NewTexts(cat, lang)
	if pending {
		v.Blocks = append(v.Blocks, ExplanationBlock{ID: "energy.drain", Level: LevelFactors, Type: BlockText, Title: t.Get("score.activity"), Text: t.Get("score.no_activity")})
	}
	for i, b := range v.Blocks {
		if b.Type != BlockContributions {
			continue
		}
		v.Blocks[i].ID = "energy.balance"
		v.Blocks[i].Title = t.Get("score.balance")
		if e.DrainSoFar != nil {
			b.Items[len(b.Items)-1].Label = t.Get("energy.equation_drain")
		}
		a, h, off := bank.DrainParts()
		if a == nil {
			break
		}
		item := func(key string, n *float64) ExplanationItem {
			r := ExplanationItem{Label: t.Get("score." + key), Tone: ToneNeutral, Text: t.Get("score.pending")}
			if n != nil {
				precision := 1
				if key == "activity" && h == nil {
					precision = 0
				}
				r.Text = t.Num(-*n, precision, true)
				r.Value = ptr(-*n)
				r.Tone = toneOf(-*n)
			} else if off {
				r.Text = t.Get("score.off")
			}
			return r
		}
		split := ExplanationBlock{ID: "energy.drain", Type: BlockContributions, Level: LevelFactors, Title: t.Get("score.drain"), Scale: energyBarScale, Items: []ExplanationItem{item("activity", a), item("heart", h)}}
		v.Blocks = slices.Insert(v.Blocks, i+1, split, ExplanationBlock{Type: BlockText, Level: LevelDetails, Text: t.Get("score.rounded")})
		break
	}
	return v
}
