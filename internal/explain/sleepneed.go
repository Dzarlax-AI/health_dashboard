package explain

import "health-receiver/internal/insight"

// PresentSleepNeed renders the sleep need that insight_day/2 publishes. dbt
// computes the hours, the basis, the night count and the window; the presenter
// only copies them and formats the hours for display. A nil need (no /2 result
// published for the date) renders as not available, never as a computed value.
func PresentSleepNeed(date string, n *insight.ResultSleepNeed, cat Catalog, lang string) ExplanationView {
	t := NewTexts(cat, lang)
	view := ExplanationView{
		Key: KeySleepNeed, Date: date, RuleVersion: SleepNeedRuleVersion, Lang: t.Lang(),
		Title: t.Get("sleep_need.title"), Value: ExplanationValue{Text: "—"}, Status: "calculated", Blocks: []ExplanationBlock{},
	}
	if n == nil {
		view.Status = "not_published"
		view.Blocks = append(view.Blocks,
			ExplanationBlock{Type: BlockSummary, Level: LevelSummary, Tone: ToneInfo, Text: t.Get("sleep_need.unavailable")},
			ExplanationBlock{Type: BlockNotes, Level: LevelFactors, Items: []ExplanationItem{{Text: t.Get("sleep_need.unavailable"), Tone: ToneInfo}}},
		)
		return view
	}

	hours := ""
	if n.Hours != nil {
		hours = t.Num(*n.Hours, 1, false) + " " + t.Get("sleep.unit_h")
		view.Value.Text = hours
	}
	var summary string
	switch {
	case n.Hours == nil:
		summary = t.Get("sleep_need.summary_none")
	case n.Basis == "goal":
		summary = t.Fill("sleep_need.summary_goal", map[string]string{"hours": hours})
	default:
		summary = t.Fill("sleep_need.summary_usual", map[string]string{"hours": hours, "n": t.Int(n.N)})
	}
	view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockSummary, Level: LevelSummary, Tone: ToneNeutral, Text: summary})

	basis := t.Lookup("sleep_need.basis", n.Basis, "sleep_need.basis_none")
	facts := []ExplanationItem{{Label: t.Get("sleep_need.basis_label"), Text: basis}}
	if n.Hours != nil {
		label := t.Get("sleep_need.median")
		if n.Basis == "goal" {
			label = t.Get("sleep_need.goal")
		}
		facts = append(facts, ExplanationItem{Label: label, Text: hours})
	}
	facts = append(facts, ExplanationItem{Label: t.Get("sleep.nights"), Text: t.Int(n.N)})
	if n.Window.From != "" || n.Window.To != "" {
		facts = append(facts, ExplanationItem{Label: t.Get("sleep.window"), Text: t.Fill("sleep_need.window_value", map[string]string{
			"a": n.Window.From, "b": n.Window.To,
		})})
	}
	view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockFacts, Level: LevelDetails, Items: facts})
	return view
}
