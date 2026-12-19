package explain

import (
	"fmt"

	"health-receiver/internal/health"
)

// PresentSleepDuration renders the main-night duration comparison. Every
// number is an existing field of the comparison, only formatted.
func PresentSleepDuration(date, ruleVersion string, s health.SleepDurationExplanation, cat Catalog, lang string) ExplanationView {
	t := NewTexts(cat, lang)
	dur := func(minutes int) string {
		return fmt.Sprintf("%d %s %02d %s", minutes/60, t.Get("sleep.unit_h"), minutes%60, t.Get("sleep.unit_min"))
	}
	view := ExplanationView{
		Key: KeySleepDuration, Date: date, RuleVersion: ruleVersion, Lang: t.Lang(),
		Title: t.Get("sleep.title"), Value: ExplanationValue{Text: "—"}, Status: s.Status, Blocks: []ExplanationBlock{},
	}
	view.Blocks = append(view.Blocks, sleepSummary(t, s, dur))
	if s.DurationMinutes != nil {
		view.Value.Text = dur(*s.DurationMinutes)
	}

	if s.Status == health.SleepComparisonAvailable && s.DeltaMinutes != nil {
		d := float64(*s.DeltaMinutes)
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockChanges, Level: LevelFactors, Items: []ExplanationItem{{
			Label: t.Get("sleep.vs_usual"),
			Text:  fmt.Sprintf("%+d %s", *s.DeltaMinutes, t.Get("sleep.unit_min")),
			Value: &d, Tone: toneOf(d),
		}}})
	}

	var facts []ExplanationItem
	if s.DurationMinutes != nil {
		facts = append(facts, ExplanationItem{Label: t.Get("sleep.duration"), Text: dur(*s.DurationMinutes)})
	}
	if s.ReferenceMinutes != nil {
		facts = append(facts, ExplanationItem{Label: t.Get("sleep.usual"), Text: dur(*s.ReferenceMinutes)})
	}
	if s.EligibleNights != nil {
		facts = append(facts, ExplanationItem{Label: t.Get("sleep.nights"), Text: t.Int(*s.EligibleNights)})
	}
	if s.WindowStart != "" {
		facts = append(facts, ExplanationItem{Label: t.Get("sleep.window"), Text: t.Fill("sleep.window_value", map[string]string{
			"a": s.WindowStart, "b": s.WindowEndExclusive,
		})})
	}
	if s.Source != "" {
		facts = append(facts, ExplanationItem{Label: t.Get("sleep.source"), Text: s.Source})
	}
	if len(facts) > 0 {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockFacts, Level: LevelDetails, Items: facts})
	}

	var notes []ExplanationItem
	if s.Status != health.SleepComparisonAvailable {
		notes = append(notes, ExplanationItem{Text: t.Lookup("sleep.status", s.Status, "sleep.status_unavailable"), Tone: ToneWarning})
	}
	if health.NightMayChange(s.Finalization, s.Capture, s.Assessment) {
		notes = append(notes, ExplanationItem{Text: t.Get("sleep.preliminary"), Tone: ToneInfo})
	}
	if len(notes) > 0 {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockNotes, Level: LevelFactors, Items: notes})
	}
	return view
}
