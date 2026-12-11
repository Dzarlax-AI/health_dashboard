package insight

// The presenter as it was before insight_day/3 (internal/insight/present.go at
// origin/main d22b3efe): verdict decisions taken in Go. Kept verbatim, only
// renamed, as the oracle the dbt-driven presentation must equal. Do not edit
// the logic; delete with the last readable /2 result.

import (
	"math"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// oracleDayPart is morning before 12:00, day until 19:00 and evening after.
func oracleDayPart(t time.Time) string {
	switch h := t.Hour(); {
	case h < 12:
		return "morning"
	case h < 19:
		return "day"
	default:
		return "evening"
	}
}

// pastBedtime says whether now (before the wake time, after midnight) is past
// the usual bedtime. A bedtime before midnight (later in the clock than the
// wake time) is always past by then.
func oraclePastBedtime(nowMin, bedMin, wakeMin int) bool {
	return bedMin > wakeMin || nowMin >= bedMin
}

func (r renderer) oracleFinding(f ResultFinding, echoMismatch bool) (health.InsightFinding, bool) {
	if echoMismatch && f.Kind == "trend_positive" {
		return health.InsightFinding{}, false
	}
	text, detail := r.findingText(f)
	if text == "" {
		return health.InsightFinding{}, false
	}
	return health.InsightFinding{
		Key: f.FindingKey, Kind: f.Kind, Direction: f.Direction, Novelty: f.Novelty, Rank: f.Rank, Safety: f.Safety,
		Text: text, Detail: detail, ExplanationKey: f.ExplanationKey, Destination: destination(f),
	}, true
}

// dropTrend says whether positive-trend findings must not be shown: a stand-in
// (not the exact revision) whose readiness echo differs from the briefing's, or
// whose current briefing mode suppresses trends (trend.suppress_modes, e.g. a
// rest day), is judged by the current briefing, not by the older result.
func oracleDropTrend(in RenderInput) bool {
	res := in.Result
	if res == nil || in.Source == SourceExact {
		return false
	}
	if res.Verdict.ReadinessEcho != nil && int(math.Round(*res.Verdict.ReadinessEcho)) != in.Readiness {
		return true
	}
	if in.Decision != nil {
		if p := dbtmetrics.Presentation().InsightPolicy; p != nil {
			for _, m := range p.Trend.SuppressModes {
				if m == in.Decision.Mode {
					return true
				}
			}
		}
	}
	return false
}

// domainTexts gives the line every released-client domain card shows. A domain
// is "as usual" only in the usual state (design section 4.8).
func (r renderer) oracleDomainTexts(in RenderInput) map[string]string {
	out := map[string]string{}
	res := in.Result
	if res == nil {
		for _, k := range []string{"recovery", "sleep", "energy"} {
			out[k] = r.text("domain.updating")
		}
		return out
	}
	findings := map[string]string{}
	for _, f := range res.Findings {
		if v, ok := r.oracleFinding(f, oracleDropTrend(in)); ok {
			findings[f.FindingKey] = v.Text
		}
	}
	tileLine := func(domain string) string {
		var parts []string
		for _, t := range res.Monitor {
			if (t.State == "above" || t.State == "below") && tileDomain(t.Key) == domain {
				parts = append(parts, r.tileLabel(t.Key)+" "+r.stateWord(t.State))
			}
		}
		return strings.Join(parts, ", ")
	}
	for _, d := range res.Domains {
		switch d.State {
		case "usual":
			out[d.Key] = r.text("domain.usual")
		case "insufficient":
			if p, ok := r.c.Phrases["insufficient"]; ok {
				out[d.Key] = p.For(r.lang)
			}
		default: // shown, omitted
			line := findings[d.FindingKey]
			if line == "" || d.State == "omitted" {
				if tl := tileLine(d.Key); tl != "" {
					line = tl
				}
			}
			if line == "" {
				line = findings[d.FindingKey]
			}
			out[d.Key] = line
		}
	}
	return out
}

// Render builds the presentation of one revision.
func oracleRender(in RenderInput) *View {
	r := renderer{c: dbtmetrics.Presentation(), lang: in.Lang, daily: in.Result != nil && in.Result.Version >= 1 && in.Result.Version < 5}
	part := oracleDayPart(in.Now)
	v := &health.InsightVerdict{DayPart: part, State: "ready"}
	if in.Decision != nil {
		v.Mode = in.Decision.Mode
	}
	readiness := in.Readiness
	v.Readiness = &readiness
	res := in.Result
	view := &View{Verdict: v, DomainTexts: r.oracleDomainTexts(in)}
	v.Revision = &health.InsightRevisionInfo{Source: in.Source, InputHash: in.InputHash}
	if res != nil {
		v.Revision.PolicyRev = res.PolicyRev
	}

	titleFor := func(mode string) string { return r.text("verdict." + mode + "." + part) }
	modeAction := func(mode string) string {
		if p := r.c.InsightPolicy; p != nil {
			return p.ModeActions[mode]
		}
		return ""
	}
	setAction := func(id string) {
		if id == "" {
			return
		}
		if t := r.action(id); t != "" {
			v.Action = &health.InsightAction{ID: id, Text: t}
		}
	}
	decisionTitle, decisionReason := "", ""
	if in.Decision != nil {
		decisionTitle, decisionReason = in.Decision.Label, in.Decision.Reason
	}

	// A revision that is not the exact one never speaks for a different mode:
	// while the current receipt is pending, a delivered result of another mode
	// (a push_hard headline on a rest day) would contradict the briefing. The
	// verdict then keeps the briefing's own mode, title and action.
	staleVerdict := res == nil
	if res != nil && in.Source != SourceExact && in.Decision != nil && res.Verdict.Mode != in.Decision.Mode {
		staleVerdict = true
	}
	if res != nil {
		echoMismatch := oracleDropTrend(in)
		view.Monitor = r.monitor(res)
		for _, f := range res.Findings {
			if item, ok := r.oracleFinding(f, echoMismatch); ok {
				view.Findings = append(view.Findings, item)
			}
		}
		for _, l := range res.Lines {
			if item, ok := r.line(l); ok {
				view.Lines = append(view.Lines, item)
			}
		}
		for _, o := range res.Omitted {
			if IsWeekShift(o.FindingKey) {
				if text := r.text("insight." + o.FindingKey + ".full"); text != "" {
					view.omittedShifts = append(view.omittedShifts, health.InsightFinding{Key: o.FindingKey, Kind: o.Kind, Direction: o.Direction, Text: text})
				}
			}
		}
	}
	// The bedtime hint does not depend on the verdict state: it survives the
	// waiting, stale-watch and no-measurements returns below.
	if res != nil && res.Evening != nil && part == "evening" {
		wake, bed := ClockMinutes(res.Evening.WakeMin), ClockMinutes(res.Evening.BedtimeMin)
		view.Evening = &health.InsightEvening{Wake: wake, Bedtime: bed, Text: r.text("evening.bedtime", "wake", wake, "bedtime", bed)}
	}
	if staleVerdict {
		v.State = "ready"
		if v.Mode != "" {
			v.Title = titleFor(v.Mode)
			setAction(modeAction(v.Mode))
		}
		if v.Title == "" {
			v.Title = decisionTitle
		}
		v.Reason = decisionReason
		return view
	}

	state := res.Verdict.State
	switch {
	case state == "waiting_sleep" && !in.PastMorningCap:
		// dbt has no night for the new day yet. Before the usual wake time it is
		// still night: a bedtime nudge instead of an assessment. Past it, the
		// provisional mode dbt computed from pulse, HRV and energy is shown as a
		// preliminary verdict that the night will update.
		nowMin := in.Now.Hour()*60 + in.Now.Minute()
		if wake := in.wakeMin(7 * 60); nowMin < wake {
			r.oracleNight(in, view, nowMin, wake)
		} else {
			r.oraclePreliminary(in, view)
		}
		return view
	case state == "stale_watch":
		if in.WatchSilent {
			v.State = "stale_watch"
			v.Title = r.text("verdict.stale_watch")
		} else {
			v.State = "no_measurements"
			v.Title = r.text("verdict.no_measurements")
		}
		return view
	}
	if mode := res.Verdict.Mode; mode != "" && mode != "unknown" {
		v.Title = titleFor(mode)
	}
	if v.Title == "" {
		v.Title = decisionTitle
	}
	// Reason: the rank 1 finding, else all-usual, else the decision's own text.
	switch key := res.Verdict.ReasonKey; {
	case res.Verdict.ReasonFindingID != "":
		v.ReasonFindingKey = res.Verdict.ReasonFindingID
		for _, f := range res.Findings {
			if f.FindingKey != res.Verdict.ReasonFindingID {
				continue
			}
			switch {
			case f.Kind == "signal":
				v.Reason = r.text("verdict.reason.signal", "name", r.findingName(f), "state", r.stateWord(f.Direction))
			default:
				v.Reason = r.text(key)
			}
		}
	case key == "verdict.reason.mode_only":
		v.Reason = decisionReason
	default:
		v.Reason = r.text(key)
	}
	if v.Reason == "" {
		v.Reason = decisionReason
	}
	setAction(res.Verdict.ActionID)

	// Assessed and updated captions.
	if in.AssessedAt != nil {
		t := in.AssessedAt.In(in.Now.Location())
		v.AssessedAt = in.AssessedAt
		v.AssessedLabel = r.text("verdict.assessed", "time", t.Format("15:04"))
	}
	if in.Delivered != nil && in.UpdatedAt != nil &&
		(in.Delivered.Mode != res.Verdict.Mode || in.Delivered.ReasonFindingID != res.Verdict.ReasonFindingID) {
		reason := in.UpdateReason
		if reason == "" {
			reason = "other"
		}
		v.UpdatedAt = in.UpdatedAt
		v.UpdateReason = reason
		v.UpdateLabel = r.text("verdict.updated", "time", in.UpdatedAt.In(in.Now.Location()).Format("15:04"),
			"reason", r.text("verdict.update_reason."+reason))
	}

	return view
}

// night renders the night before the usual wake time: a title, one line about
// bedtime, no action and no findings. The monitor tiles stay as published; the
// bedtime hint of the evening is stale by now and is dropped.
func (r renderer) oracleNight(in RenderInput, view *View, nowMin, wake int) {
	v := view.Verdict
	v.State, v.DayPart, v.Mode = "night", "evening", ""
	v.Title = r.text("verdict.night")
	v.Reason = r.text("verdict.night.calm")
	if bed, ok := in.bedtimeMin(); ok && oraclePastBedtime(nowMin, bed, wake) {
		v.Reason = r.text("verdict.night.late")
	}
	view.Findings, view.Lines, view.Evening = nil, nil, nil
}

// oraclePreliminaryModes are the modes a preliminary verdict may speak for.
var oraclePreliminaryModes = map[string]bool{"push_hard": true, "moderate": true, "active_recovery": true, "rest": true}

// preliminary renders the morning past the usual wake time while the night has
// not arrived: the provisional mode of the result with a "Preliminary" badge
// and a reason that says the night will update it.
func (r renderer) oraclePreliminary(in RenderInput, view *View) {
	v, res := view.Verdict, in.Result
	v.State = "preliminary"
	v.Badge = r.text("verdict.preliminary_badge")
	v.Reason = r.text("verdict.reason.preliminary")
	mode := res.Verdict.Mode
	actionID := res.Verdict.ActionID
	if mode == "push_hard" {
		// Without the night the recovery picture is incomplete (no sleep
		// duration, no overnight vitals), so a hard day is never recommended on
		// pulse and HRV alone: the presentation caps it to a steady day until the
		// night arrives and the exact revision speaks for itself.
		mode = "moderate"
		actionID = ""
		if p := r.c.InsightPolicy; p != nil {
			actionID = p.ModeActions[mode]
		}
	}
	v.Mode = ""
	if oraclePreliminaryModes[mode] {
		v.Mode = mode
		v.Title = r.text("verdict." + mode + "." + v.DayPart)
		if actionID == "" || actionID == "none" {
			if p := r.c.InsightPolicy; p != nil {
				actionID = p.ModeActions[mode]
			}
		}
		if actionID != "" && actionID != "none" {
			if t := r.action(actionID); t != "" {
				v.Action = &health.InsightAction{ID: actionID, Text: t}
			}
		}
	}
	if v.Title == "" && in.Decision != nil && in.Decision.Mode != "push_hard" {
		v.Title = in.Decision.Label
	}
	if v.Title == "" {
		v.Title = r.text("verdict.waiting_sleep")
	}
	if in.AssessedAt != nil {
		v.AssessedAt = in.AssessedAt
		v.AssessedLabel = r.text("verdict.assessed", "time", in.AssessedAt.In(in.Now.Location()).Format("15:04"))
	}
}

// oracleDeriveUpdateReason is storage.deriveUpdateReason at origin/main
// (internal/storage/insight_day.go), with the delivered finding keys passed
// directly.
func oracleDeriveUpdateReason(prev, cur *Inputs, res *Result, deliveredKeys []string) string {
	contains := func(list []string, s string) bool {
		for _, v := range list {
			if v == s {
				return true
			}
		}
		return false
	}
	for _, f := range res.Findings {
		if f.FindingKey == "illness_like" && !contains(deliveredKeys, "illness_like") {
			return "illness_signal"
		}
	}
	last := func(in *Inputs) (Point, bool) {
		for _, p := range in.Series["sleep_duration"] {
			if p.Date == in.Date {
				return p, true
			}
		}
		return Point{}, false
	}
	a, aok := last(prev)
	b, bok := last(cur)
	if aok != bok || (aok && Round3(a.Value) != Round3(b.Value)) {
		return "sleep_corrected"
	}
	if prev.Readiness != nil && cur.Readiness != nil && *prev.Readiness != *cur.Readiness {
		return "recovery_changed"
	}
	return "other"
}
