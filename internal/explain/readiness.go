package explain

import (
	"health-receiver/internal/health"
)

const (
	// readinessBarScale is the contribution (score points) that fills half of
	// a signed bar. It is presentation geometry, not part of the score.
	readinessBarScale = 25.0
)

var readinessComponentOrder = []string{"hrv", "rhr", "sleep"}

// readinessComponentExplanation links a scored component row to the
// explanation that details it.
var readinessComponentExplanation = map[string]string{"hrv": KeyHRV, "rhr": KeyRestingHR}

func toneOf(v float64) string {
	switch {
	case v > 0:
		return TonePositive
	case v < 0:
		return ToneNegative
	}
	return ToneNeutral
}

func ptr(v float64) *float64 { return &v }

// PresentReadiness renders a ReadinessExplanation. It performs no scoring:
// every number shown is an existing field of e, only formatted.
func PresentReadiness(e health.ReadinessExplanation, cat Catalog, lang string) ExplanationView {
	t := NewTexts(cat, lang)
	whole := func(v int) string { return t.Int(v) }
	pts := func(v float64) string { return t.Num(v, 1, true) }
	compLabel := func(k string) string {
		if name := t.presentationName(readinessCatalogIDs[k]); name != "" {
			return name
		}
		return t.Lookup("readiness.comp", k, "readiness.comp_generic")
	}
	capLabel := func(r string) string { return t.Lookup("readiness.cap", r, "readiness.cap_generic") }

	view := ExplanationView{
		Key:         KeyReadiness,
		Date:        e.Date,
		RuleVersion: e.Envelope().RuleVersion,
		Lang:        t.Lang(),
		Title:       t.Fill("readiness.title", map[string]string{"n": whole(e.Displayed)}),
		Value:       ExplanationValue{Text: whole(e.Displayed), Band: e.Band},
		Status:      e.Status,
		Blocks:      []ExplanationBlock{},
	}

	if e.Status == health.ExplanationStatusNoComponents || e.Status == health.ExplanationStatusInsufficientComponents {
		// Formula 4: no score. Say so, name the components that did count, and stop.
		view.Title = t.Get("readiness.title_no_score")
		view.Value = ExplanationValue{Text: "\u2013"}
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockText, Level: LevelSummary, Text: t.Get("readiness.no_signals")})
		var items []ExplanationItem
		for _, c := range e.Components {
			items = append(items, ExplanationItem{Label: compLabel(c.Key), Text: pts(c.Points), Value: ptr(c.Points), Tone: toneOf(c.Points)})
		}
		if len(items) > 0 {
			view.Blocks = append(view.Blocks, ExplanationBlock{
				Type: BlockContributions, Level: LevelFactors, Title: t.Get("readiness.components"), Scale: readinessBarScale, Items: items,
			})
		}
		view.Blocks = append(view.Blocks, scaleNote(t.Get("readiness.scale_note")))
		return view
	}

	var lowering []health.ExplanationCap
	for _, c := range e.Steps.Caps {
		if c.After < c.Before {
			lowering = append(lowering, c)
		}
	}
	missing := map[string]string{}
	for _, l := range e.Limitations {
		if l.Code == "component_unavailable" {
			missing[l.Component] = l.Reason
		}
	}
	byKey := map[string]health.ExplanationComponent{}
	for _, c := range e.Components {
		byKey[c.Key] = c
	}
	keys := append([]string{}, readinessComponentOrder...)
	for _, c := range e.Components {
		if !contains(keys, c.Key) {
			keys = append(keys, c.Key)
		}
	}

	// 0. level 1 summary, always first.
	partial := len(missing) > 0
	view.Blocks = append(view.Blocks, readinessSummary(t, e, lowering, partial))

	// 1. equation (level 3): base + component points, caps, result.
	terms := []ExplanationTerm{{Label: t.Get("readiness.base"), Text: t.Num(e.Steps.Intercept, 0, false)}}
	for _, k := range keys {
		if c, ok := byKey[k]; ok {
			terms = append(terms, ExplanationTerm{Label: compLabel(k), Text: pts(c.Points), Tone: toneOf(c.Points)})
		}
	}
	for _, c := range lowering {
		terms = append(terms, ExplanationTerm{
			Label: t.Get("readiness.cap_lead") + ": " + capLabel(c.Reason),
			Text:  whole(c.Before) + " → " + whole(c.After),
			Tone:  ToneWarning,
		})
	}
	terms = append(terms, ExplanationTerm{Label: t.Get("readiness.result"), Text: whole(e.Displayed), Result: true})
	view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockEquation, Level: LevelDetails, Terms: terms})

	// 2. neutral text, or contributions.
	if e.Status == health.ExplanationStatusNeutral {
		caps := ""
		if len(lowering) > 0 {
			caps = t.Get("readiness.neutral_caps")
		}
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockText, Level: LevelFactors, Text: t.Fill("readiness.neutral", map[string]string{
			"n": t.Num(e.Steps.Intercept, 0, false), "caps": caps,
		})})
	} else {
		var items []ExplanationItem
		for _, k := range keys {
			if c, ok := byKey[k]; ok {
				items = append(items, ExplanationItem{
					Label: compLabel(k), Text: pts(c.Points), Value: ptr(c.Points), Tone: toneOf(c.Points),
					ExplanationKey: readinessComponentExplanation[k],
				})
			} else if reason, ok := missing[k]; ok {
				items = append(items, ExplanationItem{
					Label: compLabel(k), Text: t.Lookup("readiness.reason", reason, "readiness.reason_generic"), Tone: ToneNeutral,
				})
			}
		}
		if len(items) > 0 {
			view.Blocks = append(view.Blocks, ExplanationBlock{
				Type: BlockContributions, Level: LevelFactors, Title: t.Get("readiness.components"), Scale: readinessBarScale, Items: items,
			})
		}
	}

	// 3. caps and limitations as notes.
	var notes []ExplanationItem
	for _, c := range lowering {
		notes = append(notes, ExplanationItem{
			Text: t.Get("readiness.cap_lead") + ": " + capLabel(c.Reason) + " (" + whole(c.Before) + " → " + whole(c.After) + ")",
			Tone: ToneWarning,
		})
	}
	for _, l := range e.Limitations {
		if l.Code == "previous_day_unavailable" || l.Code == "baseline_unavailable" {
			notes = append(notes, ExplanationItem{Text: t.Get("readiness.limit_" + l.Code), Tone: ToneInfo})
		}
	}
	if len(notes) > 0 {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockNotes, Level: LevelFactors, Title: t.Get("readiness.caps"), Tone: ToneWarning, Items: notes})
	}

	// 4. changes against yesterday and against the baseline.
	// movers are the server's choice (top_movers_vs_*): shown as they come.
	moverBlock := func(titleKey string, cmp *health.ExplanationComparison, movers []health.ExplanationMover) {
		if cmp == nil {
			return
		}
		title := t.Fill(titleKey, map[string]string{"a": whole(cmp.Displayed), "b": whole(e.Displayed)})
		rows := movers
		if len(rows) == 0 {
			view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockText, Level: LevelFactors, Title: title, Text: t.Get("readiness.no_change")})
			return
		}
		items := make([]ExplanationItem, 0, len(rows))
		for _, m := range rows {
			label := t.Get("readiness.rounding")
			switch m.Kind {
			case health.ExplanationMoverComponent:
				label = compLabel(m.Key)
			case health.ExplanationMoverCap:
				label = capLabel(m.Key)
			}
			item := ExplanationItem{Label: label, Text: pts(m.DeltaPoints), Value: ptr(m.DeltaPoints), Tone: toneOf(m.DeltaPoints)}
			switch m.Note {
			case health.ExplanationNoteAbsentToday:
				item.Detail = t.Get("readiness.mover_absent_today")
			case health.ExplanationNoteAbsentBefore:
				item.Detail = t.Get("readiness.mover_absent_before")
			}
			items = append(items, item)
		}
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockChanges, Level: LevelFactors, Title: title, Items: items})
	}
	moverBlock("readiness.changes_yesterday", e.PreviousDay, e.TopMoversVsPreviousDay)
	moverBlock("readiness.changes_baseline", e.Baseline, e.TopMoversVsBaseline)

	// 5. facts (level 3): baselines, distance from usual and confidence.
	var facts []ExplanationItem
	for _, b := range e.Baselines {
		vals := map[string]string{"n": whole(b.N)}
		text := t.Fill("readiness.baseline_insufficient", vals)
		if b.Center != nil {
			vals["center"] = t.Num(*b.Center, 1, false)
			switch {
			case b.State == "valid" && b.Spread != nil:
				vals["spread"] = t.Num(*b.Spread, 1, false)
				text = t.Fill("readiness.baseline_value", vals)
			case b.State == "zero_spread":
				text = t.Fill("readiness.baseline_zero_spread", vals)
			}
		}
		facts = append(facts, ExplanationItem{
			Label: t.Fill("readiness.baseline_label", map[string]string{"c": compLabel(b.Key)}), Text: text,
		})
	}
	if e.Status != health.ExplanationStatusNeutral {
		for _, k := range keys {
			if c, ok := byKey[k]; ok {
				if c.ZRaw != nil && c.ZClipped != nil && *c.ZRaw != *c.ZClipped {
					facts = append(facts, ExplanationItem{
						Label: t.Fill("readiness.z_label", map[string]string{"c": compLabel(k)}),
						Text:  t.Fill("readiness.sleep_clip", map[string]string{"raw": t.Num(*c.ZRaw, 1, true), "clipped": t.Num(*c.ZClipped, 1, true)}),
					})
				}
				facts = append(facts, ExplanationItem{
					Label: t.Fill("readiness.z_label", map[string]string{"c": compLabel(k)}),
					Text:  t.Fill("readiness.z_detail", map[string]string{"z": t.Num(c.Z, 1, true)}),
				})
			}
		}
	}
	if e.Confidence != "" {
		facts = append(facts, ExplanationItem{Label: t.Get("readiness.confidence"), Text: t.Lookup("readiness.confidence", e.Confidence, "readiness.confidence_low")})
	}
	if len(facts) > 0 {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockFacts, Level: LevelDetails, Items: facts})
	}
	view.Blocks = append(view.Blocks, scaleNote(t.Get("readiness.scale_note")))
	return view
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
