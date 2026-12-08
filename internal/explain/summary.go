package explain

import (
	"health-receiver/internal/health"
)

// State words of the metric presentation catalog.
const (
	stateHigher = "higher"
	stateLower  = "lower"
	stateUsual  = "usual"
)

const (
	// readinessUsualBand is the distance (score points) from the person's
	// usual readiness inside which the day counts as "about usual". It only
	// picks a catalog sentence; it is not part of the score.
	readinessUsualBand = 5
	// sleepUsualBandMinutes is the same for the sleep duration comparison.
	sleepUsualBandMinutes = 15
)

// readinessDataCaps are cap reasons that mean "data is incomplete", not "the
// body asks for rest".
var readinessDataCaps = map[string]bool{
	"missing_same_day_evidence": true,
	"hrv_provisional":           true,
	"hrv_sparse":                true,
}

// readinessCatalogIDs maps readiness component keys to catalog entry ids.
var readinessCatalogIDs = map[string]string{
	"hrv":   "heart_rate_variability",
	"rhr":   "resting_heart_rate",
	"sleep": "sleep_total",
}

// presentationName is the reader-facing name of a catalog entry, "" when the
// catalog in use does not have it.
func (t Texts) presentationName(id string) string {
	key := "presentation.name." + id
	if id != "" && t.Has(key) {
		return t.Get(key)
	}
	return ""
}

func summaryBlock(text, action, tone string) ExplanationBlock {
	return ExplanationBlock{Type: BlockSummary, Level: LevelSummary, Text: text, Action: action, Tone: tone}
}

func (t Texts) actionText(id string) string {
	if id == "" {
		return ""
	}
	return t.Get("presentation.action." + id)
}

// readinessSummary builds the level 1 block from values the explanation
// already holds. It never changes a number: the only figure it may show is
// the displayed score, in the neutral state.
func readinessSummary(t Texts, e health.ReadinessExplanation, lowering []health.ExplanationCap, partial bool) ExplanationBlock {
	// worst is the cap that lowered the score most; worstHealth the same among
	// health caps only, so a data-only reason never stands in for a health one.
	var worst, worstHealth *health.ExplanationCap
	for i := range lowering {
		c := &lowering[i]
		if worst == nil || c.Before-c.After > worst.Before-worst.After {
			worst = c
		}
		if !readinessDataCaps[c.Reason] && (worstHealth == nil || c.Before-c.After > worstHealth.Before-worstHealth.After) {
			worstHealth = c
		}
	}
	// A health ceiling counts even when the score is already below it: the
	// body still asks for a lighter day. It is named as a signal, not as
	// something that lowered the score.
	var activeHealth *health.ExplanationCap
	for i := range e.Steps.Caps {
		if c := &e.Steps.Caps[i]; !readinessDataCaps[c.Reason] {
			activeHealth = c
			break
		}
	}
	healthCap := activeHealth != nil
	reason := func(c *health.ExplanationCap) string {
		return t.Lookup("readiness.cap", c.Reason, "readiness.cap_generic")
	}
	capped := func(c *health.ExplanationCap) string {
		return " " + t.Fill("summary.readiness_capped", map[string]string{"reason": reason(c)})
	}
	flagged := func(c *health.ExplanationCap) string {
		return " " + t.Fill("summary.readiness_health_flag", map[string]string{"reason": reason(c)})
	}
	healthSentence := ""
	switch {
	case worstHealth != nil:
		healthSentence = capped(worstHealth)
	case activeHealth != nil:
		healthSentence = flagged(activeHealth)
	}
	capSentence := healthSentence
	if worst != nil {
		capSentence = capped(worst)
	}

	if e.Status == health.ExplanationStatusNeutral {
		text := t.Fill("summary.readiness_neutral", map[string]string{"n": t.Int(e.Displayed)})
		action := "keep_intensity"
		if healthCap {
			// A data-only limit is already the reason for the neutral score.
			text += healthSentence
			action = "rest_day"
		}
		return summaryBlock(text, t.actionText(action), ToneInfo)
	}

	state := stateUsual
	switch {
	case healthCap || e.Band == "low":
		state = stateLower
	case e.Baseline != nil:
		switch d := e.Displayed - e.Baseline.Displayed; {
		case d >= readinessUsualBand:
			state = stateHigher
		case d <= -readinessUsualBand:
			state = stateLower
		}
	case e.Band == "optimal":
		state = stateHigher
	}
	if state == stateHigher && len(lowering) > 0 {
		state = stateUsual
	}
	text := t.Get("presentation.so_what.readiness."+state) + capSentence
	if partial {
		text += " " + t.Get(nightKey(e.FormulaVersion >= 5, "summary.readiness_partial"))
	}
	action, tone := "none", ToneNeutral
	switch state {
	case stateHigher:
		action, tone = "keep_intensity", TonePositive
	case stateLower:
		action, tone = "rest_day", ToneWarning
	}
	if partial && tone == TonePositive && e.FormulaVersion < 5 {
		tone = ToneNeutral
	}
	return summaryBlock(text, t.actionText(action), tone)
}

// sleepSummary builds the level 1 block of the sleep duration explanation.
func sleepSummary(t Texts, s health.SleepDurationExplanation, dur func(int) string) ExplanationBlock {
	noData := func(phrase string) ExplanationBlock {
		return summaryBlock(t.Get("presentation.phrase."+phrase), "", ToneInfo)
	}
	switch s.Status {
	case health.SleepComparisonAvailable:
		if s.DurationMinutes == nil || s.ReferenceMinutes == nil || s.DeltaMinutes == nil {
			return noData("updating")
		}
		state, action, tone := stateUsual, "none", TonePositive
		switch d := *s.DeltaMinutes; {
		case d >= sleepUsualBandMinutes:
			state, action, tone = stateHigher, "keep_intensity", ToneNeutral
		case d <= -sleepUsualBandMinutes:
			state, action, tone = stateLower, "earlier_bedtime", ToneWarning
		}
		text := t.Fill("presentation.finding.sleep_total", map[string]string{
			"name":  t.Get("presentation.name.sleep_total"),
			"state": t.Get("presentation.state.sleep_total." + state),
			"value": dur(*s.DurationMinutes),
			"usual": dur(*s.ReferenceMinutes),
		})
		return summaryBlock(text, t.actionText(action), tone)
	case health.SleepComparisonInsufficient:
		if s.DurationMinutes == nil {
			return noData("insufficient")
		}
		return summaryBlock(t.Fill("summary.sleep_insufficient", map[string]string{"value": dur(*s.DurationMinutes)}),
			t.actionText("none"), ToneInfo)
	case health.SleepComparisonIneligible:
		if s.DurationMinutes == nil {
			return noData("updating")
		}
		return summaryBlock(t.Fill("summary.sleep_ineligible", map[string]string{"value": dur(*s.DurationMinutes)}),
			t.actionText("none"), ToneInfo)
	case health.SleepComparisonUnavailable:
		return noData("updating")
	}
	return noData("no_data")
}
