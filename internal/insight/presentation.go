package insight

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// Presentation is the verdict-rules block of an insight_day/3 result. dbt
// decides what can be decided without the clock and the live briefing
// (Preliminary, Night, Update.Facts) and declares the rules for what cannot
// (DayParts, StandIn, Update.Rules); the presenter only applies the declared
// comparisons to its request-time facts. Results of earlier versions carry no
// block: LegacyPresentation builds the same shape from the catalog policy and
// the old receipt fields, so the presenter has one path.
type Presentation struct {
	DayParts    DayParts         `json:"day_parts"`
	StandIn     StandInRules     `json:"stand_in"`
	Preliminary PreliminaryRules `json:"preliminary"`
	Night       NightRule        `json:"night"`
	Update      UpdateRules      `json:"update"`
}

// DayParts are the hour boundaries of the verdict title: morning before
// MorningUntilHour, day before DayUntilHour, evening after.
type DayParts struct {
	MorningUntilHour int `json:"morning_until_hour"`
	DayUntilHour     int `json:"day_until_hour"`
}

// At returns the day part of t.
func (d DayParts) At(t time.Time) string {
	switch h := t.Hour(); {
	case h < d.MorningUntilHour:
		return "morning"
	case h < d.DayUntilHour:
		return "day"
	default:
		return "evening"
	}
}

// StandInRules say when a revision that is not the exact one stops speaking
// for the current briefing.
type StandInRules struct {
	// SameModeOnly: a stand-in whose mode differs from the live briefing's keeps
	// the briefing's own verdict.
	SameModeOnly bool `json:"same_mode_only"`
	// DropKinds are the finding kinds dropped from a stand-in when
	// DropOnReadinessMismatch holds and the readiness the result echoed differs
	// from the briefing's, or the live briefing mode is one of DropModes.
	DropKinds               []string `json:"drop_kinds"`
	DropOnReadinessMismatch bool     `json:"drop_on_readiness_mismatch"`
	DropModes               []string `json:"drop_modes"`
}

// PreliminaryRules are the mode and action of the verdict shown before the
// night arrives. Mode is null for a mode the preliminary verdict does not
// speak for. CapModes lists the modes that are lowered (and so never shown as
// the briefing's own either).
type PreliminaryRules struct {
	CapModes map[string]string `json:"cap_modes"`
	Mode     *string           `json:"mode"`
	ActionID *string           `json:"action_id"`
}

// NightRule is the usual bedtime in minutes after midnight and the minute of
// the night from which it is past (0 for a bedtime before midnight); both are
// null while the usual bedtime is unknown. DefaultWakeMin is the usual wake
// time assumed when the receipt has no valid typical wake time and the profile
// no morning report hour.
type NightRule struct {
	DefaultWakeMin int  `json:"default_wake_min"`
	BedtimeMin     *int `json:"bedtime_min"`
	PastFromMin    *int `json:"past_from_min"`
}

// UpdateRules name what changed between the delivered and the current
// revision: the first matching rule wins, else Fallback.
type UpdateRules struct {
	Rules    []UpdateRule        `json:"rules"`
	Fallback string              `json:"fallback"`
	Facts    map[string]*float64 `json:"facts"`
}

// UpdateRule is finding_appeared (Key is a finding key) or fact_changed (Key is
// a fact; NullChanges: a missing value on one side counts as a change).
type UpdateRule struct {
	Reason      string `json:"reason"`
	Test        string `json:"test"`
	Key         string `json:"key"`
	NullChanges bool   `json:"null_changes"`
}

// Fact keys of UpdateRules.Facts.
const (
	FactSleepToday = "sleep_today_milli"
	FactReadiness  = "readiness"
)

// DayPart is the day part of t by the catalog policy (the rule dbt publishes
// with every /3 result).
func DayPart(t time.Time) string {
	rules, _, _ := catalogRules()
	return DayParts{MorningUntilHour: rules.DayParts.MorningUntilHour, DayUntilHour: rules.DayParts.DayUntilHour}.At(t)
}

// catalogRules is the insight_policy.presentation block of the catalog.
func catalogRules() (dbtmetrics.InsightPresentationRules, map[string]string, []string) {
	p := dbtmetrics.Presentation().InsightPolicy
	if p == nil {
		return dbtmetrics.InsightPresentationRules{}, nil, nil
	}
	return p.Presentation, p.ModeActions, p.Trend.SuppressModes
}

// LegacyPresentation is the presentation of a revision whose result carries no
// presentation block (insight_day/1 and /2 results, or the fallback revision
// without a result): the catalog rules, plus the preliminary and night values
// Go derives from the result and the receipt fields exactly as the presenter
// did before /3. It exists only for revisions published before /3 and goes away
// with the last readable /2 result.
func LegacyPresentation(in RenderInput) Presentation {
	rules, modeActions, suppress := catalogRules()
	p := Presentation{
		DayParts: DayParts{MorningUntilHour: rules.DayParts.MorningUntilHour, DayUntilHour: rules.DayParts.DayUntilHour},
		StandIn: StandInRules{SameModeOnly: rules.StandIn.SameModeOnly, DropKinds: rules.StandIn.DropKinds,
			DropOnReadinessMismatch: rules.StandIn.DropOnReadinessMismatch, DropModes: suppress},
		Preliminary: PreliminaryRules{CapModes: rules.Preliminary.CapModes},
		Night:       NightRule{DefaultWakeMin: rules.Night.DefaultWakeMin},
		Update:      UpdateRules{Rules: updateRules(rules.UpdateReasons), Fallback: rules.UpdateFallback},
	}
	if res := in.Result; res != nil {
		mode, actionID := res.Verdict.Mode, res.Verdict.ActionID
		if to, capped := rules.Preliminary.CapModes[mode]; capped {
			mode, actionID = to, modeActions[to]
		}
		if slices.Contains(rules.Preliminary.Modes, mode) {
			if actionID == "" || actionID == "none" {
				actionID = modeActions[mode]
			}
			p.Preliminary.Mode = &mode
			if actionID != "" && actionID != "none" {
				p.Preliminary.ActionID = &actionID
			}
		}
	}
	if bed, ok := in.bedtimeMin(); ok {
		past := bed
		if bed > in.wakeMin(rules.Night.DefaultWakeMin) {
			past = 0
		}
		p.Night.BedtimeMin, p.Night.PastFromMin = &bed, &past
	}
	return p
}

func updateRules(in []dbtmetrics.InsightUpdateRule) []UpdateRule {
	out := make([]UpdateRule, 0, len(in))
	for _, r := range in {
		out = append(out, UpdateRule{Reason: r.Reason, Test: r.Test, Key: r.Key, NullChanges: r.NullChanges})
	}
	return out
}

// UpdateFactsFromInputs derives the update facts of a revision whose result has
// none (a pre-/3 result) from its receipt. /3 results publish them.
func UpdateFactsFromInputs(in *Inputs) map[string]*float64 {
	facts := map[string]*float64{FactSleepToday: nil, FactReadiness: nil}
	if in == nil {
		return facts
	}
	for _, p := range in.Series["sleep_duration"] {
		if p.Date == in.Date {
			milli := math.Round(p.Value * 1000)
			facts[FactSleepToday] = &milli
			break
		}
	}
	if in.Readiness != nil {
		readiness := float64(*in.Readiness)
		facts[FactReadiness] = &readiness
	}
	return facts
}

// UpdateReason says what changed between the delivered revision and the
// current one by the declared rules, in order. cur is the current result with
// its receipt (the facts of a pre-/3 result come from the receipt), prevFacts
// the facts of the delivered revision and deliveredKeys the finding keys it
// delivered. An empty rule list gives the fallback.
func UpdateReason(res *Result, cur *Inputs, prevFacts map[string]*float64, deliveredKeys []string) string {
	rules, fallback, curFacts := updateSpec(res, cur)
	for _, rule := range rules {
		switch rule.Test {
		case "finding_appeared":
			if resultHasFinding(res, rule.Key) && !slices.Contains(deliveredKeys, rule.Key) {
				return rule.Reason
			}
		case "fact_changed":
			if factChanged(prevFacts[rule.Key], curFacts[rule.Key], rule.NullChanges) {
				return rule.Reason
			}
		}
	}
	return fallback
}

func updateSpec(res *Result, cur *Inputs) ([]UpdateRule, string, map[string]*float64) {
	if res != nil && res.Version >= 3 && res.Presentation != nil {
		u := res.Presentation.Update
		return u.Rules, u.Fallback, u.Facts
	}
	rules, _, _ := catalogRules()
	return updateRules(rules.UpdateReasons), rules.UpdateFallback, UpdateFactsFromInputs(cur)
}

func resultHasFinding(res *Result, key string) bool {
	if res == nil {
		return false
	}
	for _, f := range res.Findings {
		if f.FindingKey == key {
			return true
		}
	}
	return false
}

func factChanged(prev, cur *float64, nullChanges bool) bool {
	switch {
	case prev == nil && cur == nil:
		return false
	case prev == nil || cur == nil:
		return nullChanges
	}
	return *prev != *cur
}

// rules is the presentation block of the revision: published by dbt (/3) or,
// for an earlier result or the fallback, derived (LegacyPresentation).
func (in RenderInput) rules() Presentation {
	if r := in.Result; r != nil && r.Version >= 3 && r.Presentation != nil {
		return *r.Presentation
	}
	return LegacyPresentation(in)
}

// presentationFields are the fields every /3 presentation block must carry,
// with the JSON kinds each may have ("null" allowed where a value can be
// unknown). A missing field decodes to a zero value (zero hours, a rule that
// never applies), so the decoder rejects the whole result instead of reading
// a partial block as a valid rule set; the worker's integrity check applies the
// same list before publishing.
var presentationFields = []struct {
	path  []string
	kinds string
}{
	{[]string{"day_parts", "morning_until_hour"}, "number"},
	{[]string{"day_parts", "day_until_hour"}, "number"},
	{[]string{"stand_in", "same_mode_only"}, "boolean"},
	{[]string{"stand_in", "drop_kinds"}, "array"},
	{[]string{"stand_in", "drop_on_readiness_mismatch"}, "boolean"},
	{[]string{"stand_in", "drop_modes"}, "array"},
	{[]string{"preliminary", "cap_modes"}, "object"},
	{[]string{"preliminary", "mode"}, "string null"},
	{[]string{"preliminary", "action_id"}, "string null"},
	{[]string{"night", "default_wake_min"}, "number"},
	{[]string{"night", "bedtime_min"}, "number null"},
	{[]string{"night", "past_from_min"}, "number null"},
	{[]string{"update", "rules"}, "array"},
	{[]string{"update", "fallback"}, "string"},
	{[]string{"update", "facts", FactSleepToday}, "number null"},
	{[]string{"update", "facts", FactReadiness}, "number null"},
}

// ErrIncompletePresentation marks a /3 result whose presentation block is
// missing or incomplete; readers treat such a result as unpublished.
var ErrIncompletePresentation = errors.New("incomplete insight_day/3 presentation block")

// validatePresentation checks that the result's presentation block is present
// and complete (see presentationFields).
func validatePresentation(raw []byte) error {
	var doc struct {
		Presentation json.RawMessage `json:"presentation"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if len(doc.Presentation) == 0 {
		return fmt.Errorf("%w: no presentation block", ErrIncompletePresentation)
	}
	for _, f := range presentationFields {
		node := doc.Presentation
		for _, key := range f.path {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(node, &obj); err != nil {
				return fmt.Errorf("%w: %v: %q is not in an object", ErrIncompletePresentation, f.path, key)
			}
			child, ok := obj[key]
			if !ok {
				return fmt.Errorf("%w: %v is missing", ErrIncompletePresentation, f.path)
			}
			node = child
		}
		if !jsonKindIn(node, f.kinds) {
			return fmt.Errorf("%w: %v must be %s", ErrIncompletePresentation, f.path, f.kinds)
		}
	}
	// element types and the update rules: the typed block must decode, and every
	// rule must name a known test, a key and a reason
	var typed Presentation
	if err := json.Unmarshal(doc.Presentation, &typed); err != nil {
		return fmt.Errorf("%w: %v", ErrIncompletePresentation, err)
	}
	for i, rule := range typed.Update.Rules {
		if rule.Reason == "" || rule.Key == "" || (rule.Test != "finding_appeared" && rule.Test != "fact_changed") {
			return fmt.Errorf("%w: update rule %d needs a reason, a key and a known test", ErrIncompletePresentation, i)
		}
	}
	return nil
}

func jsonKindIn(raw json.RawMessage, kinds string) bool {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	kind := "null"
	switch v.(type) {
	case float64:
		kind = "number"
	case string:
		kind = "string"
	case bool:
		kind = "boolean"
	case []any:
		kind = "array"
	case map[string]any:
		kind = "object"
	}
	for _, k := range strings.Fields(kinds) {
		if k == kind {
			return true
		}
	}
	return false
}
