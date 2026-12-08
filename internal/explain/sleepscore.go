package explain

import (
	"health-receiver/internal/health"
)

// Sleep score statuses, named after the stored confidence.
const (
	SleepScoreCalculated   = "calculated"
	SleepScoreProvisional  = "provisional"
	SleepScoreInsufficient = "insufficient"
	SleepScoreNoData       = "no_data"
)

// sleepScoreBandTone maps a band to the summary tone and action.
func sleepScoreBandTone(band string) (tone, action string) {
	switch band {
	case "restorative":
		return TonePositive, "keep_intensity"
	case "good":
		return TonePositive, "none"
	case "mixed":
		return ToneNeutral, "earlier_bedtime"
	}
	return ToneWarning, "earlier_bedtime"
}

// sleepScoreStatus names the state of the source object.
func sleepScoreStatus(q *health.SleepQualityBreakdown) string {
	switch {
	case q == nil || q.Confidence == health.SleepQualityConfidenceMissing:
		return SleepScoreNoData
	case q.ScorePct == nil:
		return SleepScoreInsufficient
	case q.Confidence == health.SleepQualityConfidenceFinal:
		return SleepScoreCalculated
	}
	return SleepScoreProvisional
}

// PresentSleepScore renders the sleep score of one night: the score and its
// three parts (length, continuity, structure) exactly as the briefing serves
// them. q nil means no sleep quality exists for the date.
func PresentSleepScore(date string, q *health.SleepQualityBreakdown, cat Catalog, lang string) ExplanationView {
	t := NewTexts(cat, lang)
	status := sleepScoreStatus(q)
	view := ExplanationView{
		Key: KeySleepScore, Date: date, RuleVersion: SleepScoreRuleVersion, Lang: t.Lang(),
		Title: t.Get("sleepscore.title_none"), Value: ExplanationValue{Text: "—"}, Status: status, Blocks: []ExplanationBlock{},
	}
	pct := func(v int) string { return t.Int(v) + "%" }
	// Scores and their parts are points on a 0-100 scale, never percent.
	pts := func(v int) string { return t.Int(v) }

	if status == SleepScoreNoData {
		view.Blocks = append(view.Blocks, summaryBlock(t.Get("presentation.phrase.no_data"), "", ToneInfo))
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockNotes, Level: LevelFactors, Items: []ExplanationItem{
			{Text: t.Get("sleepscore.status_no_data"), Tone: ToneWarning},
		}})
		return view
	}
	if status == SleepScoreInsufficient {
		view.Blocks = append(view.Blocks, summaryBlock(t.Get("sleepscore.partial"), t.actionText("none"), ToneInfo))
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockContributions, Level: LevelFactors, Title: t.Get("sleepscore.parts"), Scale: 100, Items: []ExplanationItem{
			{Label: t.Get("sleepscore.part_duration"), Text: pct(q.DurationPct)},
		}})
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockNotes, Level: LevelFactors, Title: t.Get("sleepscore.notes"), Tone: ToneInfo, Items: []ExplanationItem{
			{Text: t.Fill("sleepscore.note_partial", map[string]string{"pct": t.Int(q.DurationPct)}), Tone: ToneInfo},
			{Text: t.Get("sleepscore.note_awake_missing"), Tone: ToneInfo},
		}})
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockFacts, Level: LevelDetails, Items: sleepScoreFacts(t, q, pct)})
		return view
	}

	score := *q.ScorePct
	band := health.SleepQualityBand(score)
	view.Title = t.Fill("sleepscore.title", map[string]string{"n": t.Int(score)})
	view.Value = ExplanationValue{Text: t.Int(score), Band: band}

	// level 1. The weakest part is named only when the night was not good.
	tone, action := sleepScoreBandTone(band)
	text := t.Get("sleepscore." + band)
	type part struct {
		key string
		pct int
	}
	parts := []part{{"duration", q.DurationPct}}
	if q.ContinuityPct != nil {
		parts = append(parts, part{"continuity", *q.ContinuityPct})
	}
	if q.StructurePct != nil {
		parts = append(parts, part{"structure", *q.StructurePct})
	}
	if band == "mixed" || band == "poor" {
		weakest := parts[0]
		for _, p := range parts[1:] {
			if p.pct < weakest.pct {
				weakest = p
			}
		}
		text += " " + t.Fill("sleepscore.weakest", map[string]string{"part": t.Get("sleepscore.weak_" + weakest.key)})
	}
	if status == SleepScoreProvisional && tone == TonePositive {
		tone = ToneNeutral
	}
	view.Blocks = append(view.Blocks, summaryBlock(text, t.actionText(action), tone))

	// level 3: the parts multiply into the score.
	var terms []ExplanationTerm
	for _, p := range parts {
		terms = append(terms, ExplanationTerm{Label: t.Get("sleepscore.part_" + p.key), Text: pts(p.pct), Tone: sleepPartTone(p.pct)})
	}
	terms = append(terms, ExplanationTerm{Label: t.Get("sleepscore.result"), Text: pts(score), Result: true})
	view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockEquation, Level: LevelDetails, Terms: terms})

	// level 2: each part on its own.
	items := make([]ExplanationItem, 0, len(parts))
	for _, p := range parts {
		items = append(items, ExplanationItem{Label: t.Get("sleepscore.part_" + p.key), Text: pts(p.pct), Tone: sleepPartTone(p.pct)})
	}
	view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockContributions, Level: LevelFactors, Title: t.Get("sleepscore.parts"), Scale: 100, Items: items})

	if status == SleepScoreProvisional {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockNotes, Level: LevelFactors, Title: t.Get("sleepscore.notes"), Tone: ToneInfo, Items: []ExplanationItem{
			{Text: t.Get("sleepscore.note_low"), Tone: ToneInfo},
		}})
	}
	view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockFacts, Level: LevelDetails, Items: append(sleepScoreFacts(t, q, pct),
		ExplanationItem{Text: t.Get("sleepscore.note_rounding")})})
	view.Blocks = append(view.Blocks, scaleNote(t.Get("sleepscore.scale_note")))
	return view
}

// sleepPartTone colours a part with the same bands as the score.
func sleepPartTone(p int) string {
	switch health.SleepQualityBand(p) {
	case "restorative", "good":
		return TonePositive
	case "mixed":
		return ToneNeutral
	}
	return ToneNegative
}

func sleepScoreFacts(t Texts, q *health.SleepQualityBreakdown, pct func(int) string) []ExplanationItem {
	return []ExplanationItem{
		{Label: t.Get("sleepscore.fact_target"), Text: pct(q.DurationPct)},
		{Label: t.Get("sleepscore.fact_confidence"), Text: t.Lookup("sleepscore.confidence", q.Confidence, "sleepscore.confidence_missing")},
	}
}
