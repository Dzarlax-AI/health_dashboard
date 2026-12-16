package explain

import (
	"strings"

	"health-receiver/internal/health"
	"health-receiver/internal/insight"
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
	return presentReadiness(e, cat, lang, false)
}

func PresentScreenReadiness(e health.ReadinessExplanation, cat Catalog, lang string) ExplanationView {
	return presentReadiness(e, cat, lang, true)
}

func presentReadiness(e health.ReadinessExplanation, cat Catalog, lang string, screen bool) ExplanationView {
	t := NewTexts(cat, lang)
	// Formula 5 reads the night of the date: heart rate in sleep and HRV in sleep, not the day values.
	night := e.FormulaVersion >= 5
	whole := func(v int) string { return t.Int(v) }
	pts := func(v float64) string { return t.Num(v, 1, true) }
	compLabel := func(k string) string {
		if night && (k == "hrv" || k == "rhr") {
			return t.Get("readiness.comp_" + k + "_night")
		}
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
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockText, Level: LevelSummary, Text: t.Get(nightKey(night, "readiness.no_signals"))})
		var items []ExplanationItem
		for _, c := range e.Components {
			items = append(items, ExplanationItem{Label: compLabel(c.Key), Text: pts(c.Points), Value: ptr(c.Points), Tone: toneOf(c.Points)})
		}
		if len(items) > 0 {
			view.Blocks = append(view.Blocks, ExplanationBlock{
				Type: BlockContributions, Level: LevelFactors, Title: t.Get("readiness.components"), Scale: readinessBarScale, Items: items,
			})
		}
		view.Blocks = append(view.Blocks, scaleNote(t.Get(nightKey(night, "readiness.scale_note"))))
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
				item := ExplanationItem{Label: compLabel(k), Text: missingReasonText(t, night, k, reason), Tone: ToneNeutral}
				if night {
					item.Detail = latestNightText(t, lang, k, e)
				}
				items = append(items, item)
			}
		}
		if len(items) > 0 {
			title := t.Get("readiness.components")
			if night && e.ComponentsBasis == health.ReadinessBasisPartial && e.ComponentsUsed != nil && e.ComponentsTotal != nil {
				// "по 2 из 3": the score is renormalised over the components present; nothing is deducted.
				title += " — " + t.Fill("readiness.basis_partial", map[string]string{
					"used": whole(*e.ComponentsUsed), "total": whole(*e.ComponentsTotal)})
			}
			view.Blocks = append(view.Blocks, ExplanationBlock{
				Type: BlockContributions, Level: LevelFactors, Title: title, Scale: readinessBarScale, Items: items,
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
	moverBlock := func(id, titleKey string, cmp *health.ExplanationComparison, movers []health.ExplanationMover) {
		if cmp == nil {
			return
		}
		title := t.Fill(titleKey, map[string]string{"a": whole(cmp.Displayed), "b": whole(e.Displayed)})
		block := ExplanationBlock{Level: LevelFactors, Title: title}
		if screen {
			block.ID = "readiness." + id
			block.TabLabel = t.Get("score." + id)
			block.Subtitle = title
		}
		rows := movers
		if len(rows) == 0 {
			block.Type, block.Text = BlockText, t.Get("readiness.no_change")
			view.Blocks = append(view.Blocks, block)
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
		block.Type, block.Items = BlockChanges, items
		if screen {
			block.Scale = readinessBarScale
		}
		view.Blocks = append(view.Blocks, block)
	}
	moverBlock("previous", "readiness.changes_yesterday", e.PreviousDay, e.TopMoversVsPreviousDay)
	moverBlock("baseline", "readiness.changes_baseline", e.Baseline, e.TopMoversVsBaseline)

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
		item := ExplanationItem{
			Label: t.Fill("readiness.baseline_label", map[string]string{"c": compLabel(b.Key)}), Text: text,
		}
		if night && t.Has("readiness.window_"+b.Window) {
			item.Detail = t.Get("readiness.window_" + b.Window)
		}
		facts = append(facts, item)
	}
	if night {
		facts = append(facts, nightInputFacts(t, lang, e, compLabel)...)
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
	view.Blocks = append(view.Blocks, scaleNote(t.Get(nightKey(night, "readiness.scale_note"))))
	return view
}

// nightKey is the formula 5 variant of a text key.
func nightKey(night bool, key string) string {
	if night {
		return key + "_night"
	}
	return key
}

// missingReasonText says why a component is not in the score. A missing night or a baseline that is
// still gathering nights is stated as a plain fact; it carries no warning.
func missingReasonText(t Texts, night bool, key, reason string) string {
	if night && reason == "insufficient_observations" && (key == "hrv" || key == "rhr") {
		return t.Get("readiness.reason_night_baseline")
	}
	return t.Lookup("readiness.reason", reason, "readiness.reason_generic")
}

// latestNightText is the newest night of a missing channel with its date ("heart rate in sleep on 6 Dec:
// 52 bpm"). It reads only the latest_night_* fields, as of the explained date, and is empty without them.
func latestNightText(t Texts, lang, key string, e health.ReadinessExplanation) string {
	latest, unit, textKey := e.LatestNightHR, "vital.unit_bpm", "readiness.latest_night_hr"
	if key == "hrv" {
		latest, unit, textKey = e.LatestNightHRV, "vital.unit_ms", "readiness.latest_night_hrv"
	}
	if (key != "hrv" && key != "rhr") || latest == nil || latest.NightDate == "" || latest.NightDate == e.Date {
		return ""
	}
	date := insight.ShortDate(lang, latest.NightDate)
	if date == "" {
		return ""
	}
	return t.Fill(textKey, map[string]string{"date": date, "value": t.Num(latest.Value, 0, false) + " " + t.Get(unit)})
}

// nightInputFacts lists the night inputs of formula 5 with their window, night date, sample count and
// device. It is level 3 detail.
func nightInputFacts(t Texts, lang string, e health.ReadinessExplanation, compLabel func(string) string) []ExplanationItem {
	var out []ExplanationItem
	for _, in := range e.Inputs {
		key, unitKey := "", "vital.unit_bpm"
		switch in.Key {
		case "hrv_current_ms", "hrv_recent7_mean_ms":
			key, unitKey = "hrv", "vital.unit_ms"
		case "rhr_today", "rhr_recent7_mean":
			key = "rhr"
		}
		if key == "" || in.Value == nil || !t.Has("readiness.window_"+in.Window) {
			continue
		}
		var detail []string
		if in.NightDate != "" {
			if d := insight.ShortDate(lang, in.NightDate); d != "" {
				detail = append(detail, d)
			}
		}
		detail = append(detail, t.Fill("readiness.input_n", map[string]string{"n": t.Int(in.N)}))
		if in.Source != "" {
			detail = append(detail, in.Source)
		}
		out = append(out, ExplanationItem{
			Label:  t.Fill("readiness.input_label", map[string]string{"c": compLabel(key), "w": t.Get("readiness.window_" + in.Window)}),
			Text:   t.Num(*in.Value, 0, false) + " " + t.Get(unitKey),
			Detail: strings.Join(detail, ", "),
		})
	}
	return out
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
