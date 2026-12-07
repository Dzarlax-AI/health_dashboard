package explain

import "health-receiver/internal/health"

// PresentSection renders the status of the sleep or recovery section: the
// scored parts exactly as briefing_section_notes_v1 returned them. A nil
// section means the briefing has no such section for the date.
func PresentSection(key, date string, sec *health.BriefingSection, cat Catalog, lang string) ExplanationView {
	t := NewTexts(cat, lang)
	name := "sleep"
	if key == KeySectionRecovery {
		name = "recovery"
	}
	view := ExplanationView{
		Key: key, Date: date, RuleVersion: SectionRuleVersion, Lang: t.Lang(),
		Title: t.Get("section." + name + ".title_none"), Value: ExplanationValue{Text: "—"}, Status: "no_data", Blocks: []ExplanationBlock{},
	}
	if sec == nil || sec.Status == "" || len(sec.Steps) == 0 {
		view.Blocks = append(view.Blocks, summaryBlock(t.Get("presentation.phrase.no_data"), "", ToneInfo))
		return view
	}
	view.Status = "calculated"
	view.Title = t.Fill("section."+name+".title", map[string]string{"status": t.Get("section.status_" + sec.Status)})
	view.Value = ExplanationValue{Text: t.Get("section.status_" + sec.Status), Band: sec.Status}
	tone := ToneNeutral
	switch sec.Status {
	case "good":
		tone = TonePositive
	case "low":
		tone = ToneWarning
	}
	view.Blocks = append(view.Blocks, summaryBlock(t.Get("section."+name+"."+sec.Status), "", tone))

	var items []ExplanationItem
	var terms []ExplanationTerm
	var facts []ExplanationItem
	total := 0
	for _, s := range sec.Steps {
		if s.Key == "total" {
			total = s.Points
			continue
		}
		label := t.Get("section." + name + ".step_" + s.Key)
		points := t.Fill("section.points", map[string]string{"n": t.Int(s.Points), "max": t.Int(s.Max)})
		itemTone := ToneNegative
		switch {
		case s.Points == s.Max:
			itemTone = TonePositive
		case s.Points > 0:
			itemTone = ToneNeutral
		}
		if s.Value == nil {
			points = t.Get("section.step_missing")
			itemTone = ToneInfo
		}
		items = append(items, ExplanationItem{Label: label, Text: points, Tone: itemTone})
		if s.Value != nil {
			terms = append(terms, ExplanationTerm{Label: label, Text: t.Int(s.Points), Tone: itemTone})
			facts = append(facts, ExplanationItem{Label: label, Text: sectionStepValue(t, name, s)})
		}
	}
	if name == "sleep" {
		terms = append(terms, ExplanationTerm{Label: t.Get("section.total"), Text: t.Fill("section.points", map[string]string{"n": t.Int(total), "max": "7"}), Result: true})
	}
	view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockContributions, Level: LevelFactors, Title: t.Get("section.parts"), Scale: 3, Items: items})
	if len(terms) > 0 {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockEquation, Level: LevelDetails, Terms: terms})
	}
	view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockFacts, Level: LevelDetails, Items: facts})
	view.Blocks = append(view.Blocks, scaleNote(t.Get("section."+name+".rule")))
	return view
}

func sectionStepValue(t Texts, name string, s health.SectionStep) string {
	v := *s.Value
	switch s.Key {
	case "duration", "awake":
		return t.Fill("section.fact_hours", map[string]string{"n": t.Num(v, 1, false)})
	case "deep":
		return t.Fill("section.fact_share", map[string]string{"n": t.Num(v, 0, false)})
	case "regularity":
		return t.Num(v, 1, false)
	case "hrv":
		return t.Fill("section.fact_change_tolerance", map[string]string{"n": t.Num(v, 1, true), "tol": t.Num(*s.Aux, 1, false)})
	default:
		return t.Fill("section.fact_change", map[string]string{"n": t.Num(v, 1, true)})
	}
}
