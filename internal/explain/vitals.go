package explain

import (
	"health-receiver/internal/health"
)

// vitalUsualBandZ is how far today may sit from the person's usual, measured
// with the same distance the readiness explanation already stores, and still
// count as "about the same". It only picks a catalog sentence; it is not part
// of any score.
const vitalUsualBandZ = 0.5

const vitalBarScale = readinessBarScale

// Vital statuses.
const (
	VitalCalculated   = "calculated"
	VitalInsufficient = "insufficient"
	VitalNoData       = "no_data"
)

type vitalSpec struct {
	key         string // explanation key
	component   string // readiness component and baseline key
	catalogID   string
	todayInput  string
	recentInput string
	unitKey     string
	// higherIsGood is the catalog good_direction.
	higherIsGood bool
}

var vitalSpecs = map[string]vitalSpec{
	KeyRestingHR: {key: KeyRestingHR, component: "rhr", catalogID: "resting_heart_rate", todayInput: "rhr_today", recentInput: "rhr_recent7_mean", unitKey: "vital.unit_bpm"},
	KeyHRV:       {key: KeyHRV, component: "hrv", catalogID: "heart_rate_variability", todayInput: "hrv_current_ms", recentInput: "hrv_recent7_mean_ms", unitKey: "vital.unit_ms", higherIsGood: true},
}

// IsVitalKey reports whether key is resting_hr or hrv.
func IsVitalKey(key string) bool { _, ok := vitalSpecs[key]; return ok }

// PresentVital renders today's resting heart rate or HRV against the personal
// usual level. The numbers are the readiness explanation's own inputs,
// baselines and components, so both explanations always agree. key must be
// KeyRestingHR or KeyHRV.
func PresentVital(key string, e health.ReadinessExplanation, cat Catalog, lang string) ExplanationView {
	return presentVital(key, e, cat, lang, false)
}

// PresentVitalPartialDay is PresentVital for a value of the profile's current
// day, which Apple Health still refines during the day (the monitor tile shows
// it as "partial"). The value is shown, but it is not judged: the summary says
// the day is not over instead of the usual-level verdict ("good sign", "keep
// today light"), and the comparison sentence is left out. The effect on the
// recovery score is the readiness explanation's own and is shown unchanged.
func PresentVitalPartialDay(key string, e health.ReadinessExplanation, cat Catalog, lang string) ExplanationView {
	return presentVital(key, e, cat, lang, true)
}

func presentVital(key string, e health.ReadinessExplanation, cat Catalog, lang string, partial bool) ExplanationView {
	spec, ok := vitalSpecs[key]
	if !ok {
		spec = vitalSpecs[KeyHRV]
	}
	t := NewTexts(cat, lang)
	name := t.presentationName(spec.catalogID)
	// Formula 5: the value is the night of the date (heart rate and HRV in sleep), compared with the
	// nights of the last 30 days; the day wording of formula 4 would name the wrong window.
	night := e.FormulaVersion >= 5
	if night {
		name = t.Get("readiness.comp_" + spec.component + "_night")
	}
	view := ExplanationView{
		Key: spec.key, Date: e.Date, RuleVersion: VitalRuleVersion, Lang: t.Lang(),
		Title: t.Fill(nightKey(night, "vital.title"), map[string]string{"name": name}), Value: ExplanationValue{Text: "—"}, Blocks: []ExplanationBlock{},
	}

	var today, recent *health.ExplanationInput
	for i := range e.Inputs {
		switch e.Inputs[i].Key {
		case spec.todayInput:
			today = &e.Inputs[i]
		case spec.recentInput:
			recent = &e.Inputs[i]
		}
	}
	var comp *health.ExplanationComponent
	for i := range e.Components {
		if e.Components[i].Key == spec.component {
			comp = &e.Components[i]
		}
	}
	var base *health.ExplanationBaseline
	for i := range e.Baselines {
		if e.Baselines[i].Key == spec.component {
			base = &e.Baselines[i]
		}
	}
	reason := ""
	for _, l := range e.Limitations {
		if l.Code == "component_unavailable" && l.Component == spec.component {
			reason = l.Reason
		}
	}

	num := func(v float64) string { return t.Num(v, 0, false) }
	withUnit := func(v float64) string { return num(v) + " " + t.Get(spec.unitKey) }
	haveToday := today != nil && today.Value != nil
	if haveToday {
		view.Value.Text = withUnit(*today.Value)
	}

	// Which state of the three the source is in.
	usable := comp != nil && haveToday && base != nil && base.Center != nil && base.State != "insufficient_observations"
	switch {
	case usable:
		view.Status = VitalCalculated
	case haveToday || reason == "insufficient_observations" || (base != nil && base.State == "insufficient_observations"):
		view.Status = VitalInsufficient
	default:
		view.Status = VitalNoData
	}

	// level 1.
	var state string
	switch view.Status {
	case VitalNoData:
		phrase := "no_data"
		if reason == "missing_same_day_evidence" {
			phrase = "updating"
		}
		view.Blocks = append(view.Blocks, summaryBlock(t.Get("presentation.phrase."+phrase), "", ToneInfo))
	case VitalInsufficient:
		view.Blocks = append(view.Blocks, summaryBlock(t.Get("presentation.phrase.insufficient"), t.actionText("none"), ToneInfo))
	case VitalCalculated:
		if partial {
			view.Blocks = append(view.Blocks, summaryBlock(t.Get("presentation.phrase.partial_day"), "", ToneInfo))
			break
		}
		fallthrough
	default:
		z := 0.0
		for _, zt := range comp.ZTerms {
			if zt.Key == "today_vs_baseline" {
				z = zt.Z
			}
		}
		state = stateUsual
		switch {
		case z >= vitalUsualBandZ:
			state = stateHigher
		case z <= -vitalUsualBandZ:
			state = stateLower
		}
		view.Value.Band = state
		action, tone := "none", ToneNeutral
		if state != stateUsual {
			if movedGoodWay := (state == stateHigher) == spec.higherIsGood; movedGoodWay {
				action, tone = "none", TonePositive
				if spec.higherIsGood {
					action = "keep_intensity"
				}
			} else {
				action, tone = "rest_day", ToneWarning
			}
		}
		view.Blocks = append(view.Blocks, summaryBlock(t.Get("presentation.so_what."+spec.catalogID+"."+state), t.actionText(action), tone))
	}
	if view.Status == VitalNoData {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockNotes, Level: LevelFactors, Items: []ExplanationItem{
			{Text: t.Get(nightKey(night, "vital.status_no_reading")), Tone: nightTone(night, ToneWarning)},
		}})
		if night {
			// The newest night with its date, only from latest_night_*; never a 0 or an average.
			if latest := latestNightText(t, lang, spec.component, e); latest != "" {
				view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockNotes, Level: LevelFactors, Items: []ExplanationItem{{Text: latest, Tone: ToneInfo}}})
			}
		}
		return view
	}

	// level 2: the finding with numbers, then the effect on readiness.
	if view.Status == VitalCalculated {
		if !partial {
			view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockText, Level: LevelFactors, Text: t.Fill("presentation.finding."+spec.catalogID, map[string]string{
				"name": name, "state": t.Get("presentation.state." + spec.catalogID + "." + state),
				"value": withUnit(*today.Value), "usual": withUnit(*base.Center),
			})})
		}
		view.Blocks = append(view.Blocks, ExplanationBlock{
			Type: BlockContributions, Level: LevelFactors, Title: t.Get("vital.effect"), Scale: vitalBarScale,
			Items: []ExplanationItem{{Label: name, Text: t.Num(comp.Points, 1, true), Value: ptr(comp.Points), Tone: toneOf(comp.Points)}},
		})
	}
	var notes []ExplanationItem
	if today != nil && today.Quality == "provisional" {
		notes = append(notes, ExplanationItem{Text: t.Get("vital.note_provisional"), Tone: ToneInfo})
	}
	for _, c := range e.Steps.Caps {
		if c.Reason == "hrv_sparse" && spec.component == "hrv" {
			notes = append(notes, ExplanationItem{Text: t.Get("vital.note_sparse"), Tone: ToneInfo})
			break
		}
	}
	if view.Status == VitalInsufficient {
		notes = append(notes, ExplanationItem{Text: t.Get(nightKey(night, "vital.note_history")), Tone: ToneInfo})
	}
	if base != nil && base.State == "zero_spread" {
		notes = append(notes, ExplanationItem{Text: t.Get("vital.note_no_spread"), Tone: ToneInfo})
	}
	if len(notes) > 0 {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockNotes, Level: LevelFactors, Title: t.Get("vital.notes"), Tone: ToneInfo, Items: notes})
	}

	// level 3: today, usual, window and distance, all as stored.
	var facts []ExplanationItem
	if haveToday {
		facts = append(facts, ExplanationItem{Label: t.Get(nightKey(night, "vital.today")), Text: withUnit(*today.Value)})
		if spec.component == "hrv" {
			facts = append(facts, ExplanationItem{Label: t.Get(nightKey(night, "vital.readings")), Text: t.Int(today.N)})
		}
	}
	if recent != nil && recent.Value != nil {
		facts = append(facts, ExplanationItem{Label: t.Get(nightKey(night, "vital.recent")), Text: withUnit(*recent.Value)})
	}
	if base != nil {
		vals := map[string]string{"n": t.Int(base.N)}
		text := t.Fill("readiness.baseline_insufficient", vals)
		if base.Center != nil {
			vals["center"] = t.Num(*base.Center, 1, false)
			switch {
			case base.State == "valid" && base.Spread != nil:
				vals["spread"] = t.Num(*base.Spread, 1, false)
				text = t.Fill("readiness.baseline_value", vals)
			case base.State == "zero_spread":
				text = t.Fill("readiness.baseline_zero_spread", vals)
			}
		}
		facts = append(facts, ExplanationItem{Label: t.Fill("readiness.baseline_label", map[string]string{"c": name}), Text: text})
		if base.State != "insufficient_observations" {
			facts = append(facts, ExplanationItem{Label: t.Get(nightKey(night, "vital.days")), Text: t.Int(base.N)})
		}
	}
	if comp != nil {
		for _, zt := range comp.ZTerms {
			if zt.Key == "today_vs_baseline" {
				facts = append(facts, ExplanationItem{
					Label: t.Fill("readiness.z_label", map[string]string{"c": name}),
					Text:  t.Fill("readiness.z_detail", map[string]string{"z": t.Num(zt.Z, 1, true)}),
				})
			}
		}
	}
	if len(facts) > 0 {
		view.Blocks = append(view.Blocks, ExplanationBlock{Type: BlockFacts, Level: LevelDetails, Items: facts})
	}
	return view
}

// nightTone keeps a missing night neutral: a gap in the record is not a warning.
func nightTone(night bool, tone string) string {
	if night {
		return ToneInfo
	}
	return tone
}
