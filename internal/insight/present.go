package insight

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// Revision sources.
const (
	SourceExact     = "exact"
	SourceDelivered = "delivered"
	SourceFallback  = "fallback"
	// SourcePublished: the latest published revision of the same day and policy stands in for display
	// while the desired one is calculated (no delivered revision yet). Display only: never delivered,
	// never fresh.
	SourcePublished = "published"
)

// Delivered describes the revision delivered in today's morning report.
type Delivered struct {
	Mode            string
	ReasonFindingID string
	CapturedAt      *time.Time
	FindingKeys     []string
}

// RenderInput is everything the presentation needs besides the catalog.
type RenderInput struct {
	Lang      string
	Now       time.Time // in the profile time zone
	Source    string
	InputHash string
	// Result is nil for the fallback revision (verdict and readiness of the
	// briefing only, no findings).
	Result *Result
	// Decision and Readiness come from the briefing capture.
	Decision  *health.DailyDecision
	Readiness int
	// NoReadiness marks a day without a readiness score (formula 4): the
	// verdict then carries no readiness, never the default 0.
	NoReadiness bool
	// PastMorningCap is true once the morning budget of the profile has passed:
	// a missing night then yields a verdict from the decision, not a wait.
	PastMorningCap bool
	// CapturedAt is when the revision shown was captured.
	CapturedAt *time.Time
	Delivered  *Delivered
	// UpdateReason is derived by the caller from the receipts; empty means
	// "other".
	UpdateReason string
	UpdatedAt    *time.Time
	// AssessedAt is the capture of the delivered revision, or of the current
	// one without a delivery.
	AssessedAt *time.Time
	// RecalculatedAt is the capture of the current revision when it is not
	// the delivered one: the assessed caption then also says when the day was
	// last recalculated, unless the update caption already gives that time.
	RecalculatedAt *time.Time
	// WatchSilent is true when the watch has not written HRV or resting heart
	// rate for longer than the freshness threshold. A recent sync without
	// measurements is a neutral "no measurements yet", not a silent watch.
	WatchSilent bool
	// TypicalWakeMin and SleepNeedH come from the receipt inputs (minutes after
	// local midnight, hours). MorningReportMin is the profile's morning report
	// time, the wake time fallback. All are optional; they only pick which
	// published fields to show by time of day while no night has arrived.
	TypicalWakeMin   *int
	SleepNeedH       *float64
	MorningReportMin *int
}

// wakeMin is the usual wake time of the profile: the typical wake time of the
// receipt, else the morning report hour, else the default dbt publishes
// (Presentation.Night.DefaultWakeMin).
func (in RenderInput) wakeMin(defaultMin int) int {
	switch {
	case in.TypicalWakeMin != nil && *in.TypicalWakeMin >= 0 && *in.TypicalWakeMin < 1440:
		return *in.TypicalWakeMin
	case in.MorningReportMin != nil && *in.MorningReportMin >= 0 && *in.MorningReportMin < 1440:
		return *in.MorningReportMin
	}
	return defaultMin
}

// bedtimeMin is the usual bedtime: the evening block of the result, else the
// wake time minus the sleep need of the receipt (display arithmetic only, no
// rounding or buffer). ok is false when neither is known.
func (in RenderInput) bedtimeMin() (int, bool) {
	if in.Result != nil && in.Result.Evening != nil {
		return in.Result.Evening.BedtimeMin, true
	}
	if in.TypicalWakeMin != nil && in.SleepNeedH != nil && *in.SleepNeedH > 0 {
		bed := *in.TypicalWakeMin - int(math.Round(*in.SleepNeedH*60))
		return ((bed % 1440) + 1440) % 1440, true
	}
	return 0, false
}

// View is the presentation of one revision.
type View struct {
	Verdict  *health.InsightVerdict
	Monitor  []health.InsightMonitorTile
	Findings []health.InsightFinding
	Lines    []health.InsightFinding
	Evening  *health.InsightEvening
	// DomainTexts maps recovery, sleep and energy to the one line the released
	// clients show in the domain card.
	DomainTexts map[string]string
	// omittedShifts are week-shift findings the card limit left out: they are
	// still the briefing's alerts (Alerts lists them after cards and lines).
	omittedShifts []health.InsightFinding
}

var tileEntry = map[string]string{
	"resting_hr": "resting_heart_rate", "hrv": "heart_rate_variability", "respiratory_rate": "respiratory_rate",
	"wrist_temp": "wrist_temperature", "spo2": "blood_oxygen_saturation", "sleep_duration": "sleep_total",
}

type renderer struct {
	c    *dbtmetrics.PresentationCatalog
	lang string
	// daily is true for a result of formula 1..4, whose resting heart rate and HRV are daily
	// averages: the texts that say "during sleep" have a ".daily" variant.
	daily bool
}

func (r renderer) text(key string, vars ...string) string {
	t, ok := "", false
	if r.daily {
		t, ok = r.c.InsightText(key+".daily", r.lang)
	}
	if !ok {
		t, ok = r.c.InsightText(key, r.lang)
	}
	if !ok {
		return ""
	}
	for i := 0; i+1 < len(vars); i += 2 {
		t = strings.ReplaceAll(t, "{"+vars[i]+"}", vars[i+1])
	}
	return t
}

func (r renderer) tileLabel(key string) string { return r.text("monitor.tile." + key) }

func (r renderer) action(id string) string {
	if a, ok := r.c.Actions[id]; ok {
		return a.For(r.lang)
	}
	return ""
}

// Number formats like the reader's language: a decimal comma in ru and sr.
func Number(lang string, v float64, decimals int) string {
	s := fmt.Sprintf("%.*f", decimals, v)
	if lang == "ru" || lang == "sr" {
		s = strings.Replace(s, ".", ",", 1)
	}
	return s
}

var shortMonths = map[string][12]string{
	"en": {"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"},
	"ru": {"янв", "фев", "мар", "апр", "мая", "июн", "июл", "авг", "сен", "окт", "ноя", "дек"},
	"sr": {"jan", "feb", "mar", "apr", "maj", "jun", "jul", "avg", "sep", "okt", "nov", "dec"},
}

// ShortDate formats a YYYY-MM-DD day as "6 дек", "Dec 6" or "6. dec".
// It returns "" for anything else.
func ShortDate(lang, day string) string {
	d, err := time.Parse("2006-01-02", day)
	if err != nil {
		return ""
	}
	months, ok := shortMonths[lang]
	if !ok {
		months, lang = shortMonths["en"], "en"
	}
	m := months[d.Month()-1]
	switch lang {
	case "ru":
		return fmt.Sprintf("%d %s", d.Day(), m)
	case "sr":
		return fmt.Sprintf("%d. %s", d.Day(), m)
	}
	return fmt.Sprintf("%s %d", m, d.Day())
}

// Duration formats hours as "7 h 30 min" in the reader's language.
func Duration(lang string, hours float64) string {
	minutes := int(math.Round(math.Abs(hours) * 60))
	h, m := minutes/60, minutes%60
	hu, mu := "h", "min"
	if lang == "ru" {
		hu, mu = "ч", "мин"
	}
	switch {
	case h == 0:
		return fmt.Sprintf("%d %s", m, mu)
	case m == 0:
		return fmt.Sprintf("%d %s", h, hu)
	}
	return fmt.Sprintf("%d %s %d %s", h, hu, m, mu)
}

// ClockMinutes formats minutes after midnight as HH:MM.
func ClockMinutes(min int) string {
	return fmt.Sprintf("%02d:%02d", ((min%1440)+1440)%1440/60, ((min%1440)+1440)%1440%60)
}

func (r renderer) unit(key string) string {
	switch key {
	case "wrist_temp":
		return "°C"
	case "spo2":
		return "%"
	case "sleep_duration":
		return ""
	}
	if e, ok := r.c.Entries[tileEntry[key]]; ok {
		return e.UnitLabel.For(r.lang)
	}
	return ""
}

func displayDecimals(key string) int {
	switch key {
	case "respiratory_rate", "wrist_temp":
		return 1
	}
	return 0
}

// valueText formats a tile or finding value with its unit.
func (r renderer) valueText(key string, v float64) string {
	switch key {
	case "sleep_duration":
		return Duration(r.lang, v)
	case "wrist_temp":
		return Number(r.lang, v, 1) + " °C"
	case "spo2":
		return Number(r.lang, v, 0) + " %"
	}
	return strings.TrimSpace(Number(r.lang, v, displayDecimals(key)) + " " + r.unit(key))
}

// boundText formats a bound of a personal range.
func (r renderer) boundText(key string, v float64) string {
	return r.valueText(key, v)
}

// rangeText formats a personal range with the unit once, after the upper
// bound: "52–58 bpm", "−0.3–+0.3°", "35.6–36.2 °C". Durations keep their
// own units on both sides. absolute selects boundText (finding bounds).
func (r renderer) rangeText(key string, lo, hi float64, absolute bool) string {
	low, high := r.valueText(key, lo), r.valueText(key, hi)
	if absolute {
		low, high = r.boundText(key, lo), r.boundText(key, hi)
	}
	if key != "sleep_duration" {
		// The unit is the common suffix after the number; keep it on the upper bound only.
		var lowNum string
		switch {
		case key == "wrist_temp":
			lowNum = Number(r.lang, lo, 1)
		case key == "spo2":
			lowNum = Number(r.lang, lo, 0)
		default:
			lowNum = Number(r.lang, lo, displayDecimals(key))
		}
		if strings.HasPrefix(low, lowNum) {
			low = lowNum
		}
	}
	return r.text("monitor.range", "low", low, "high", high)
}

func (r renderer) monitor(res *Result) []health.InsightMonitorTile {
	policy := r.c.InsightPolicy
	adverse, good := map[string]string{}, map[string]string{}
	if policy != nil {
		for _, t := range policy.Monitor {
			adverse[t.Key] = t.Adverse
			good[t.Key] = t.Good
		}
	}
	tiles := make([]health.InsightMonitorTile, 0, len(res.Monitor))
	for _, t := range res.Monitor {
		tile := health.InsightMonitorTile{
			Key: t.Key, Label: r.tileLabel(t.Key), Value: t.Value, Unit: r.unit(t.Key),
			UsualLow: t.UsualLow, UsualHigh: t.UsualHigh, State: t.State,
			StateLabel: r.text("monitor.state." + t.State), AsOf: t.AsOf, ExplanationKey: t.ExplanationKey,
			Adverse: deviates(t.State) && t.State == adverse[t.Key],
			// The good direction gets the good colour; a metric without one
			// (a target band) stays neutral.
			Favorable: deviates(t.State) && good[t.Key] != "" && t.State == good[t.Key],
		}
		if t.State == "partial" && t.StateReason == "provisional_night" {
			// insight_day/5: the night of the day is not committed yet. The state stays "partial"
			// (the wire contract has no new state); the label says "preliminary".
			tile.StateLabel = r.text("monitor.state.provisional")
		}
		if t.Value != nil {
			tile.ValueText = r.valueText(t.Key, *t.Value)
		}
		if t.UsualLow != nil && t.UsualHigh != nil {
			tile.RangeText = r.rangeText(t.Key, *t.UsualLow, *t.UsualHigh, false)
		}
		if t.Key == "respiratory_rate" || t.Key == "spo2" {
			tile.Note = r.text("monitor.note.night")
		}
		if t.StateReason == "no_value_today" {
			// Today has no value yet: the tile shows the latest earlier one and
			// names its day, like the sleep screen does until the new night comes.
			tile.RangeText, tile.UsualLow, tile.UsualHigh = "", nil, nil
			switch day := ShortDate(r.lang, t.AsOf); {
			case t.Value != nil && day != "":
				tile.StateLabel = r.text("monitor.state.as_of", "date", day)
			case nightTile(t.Key) && !r.daily:
				// insight_day/5+ only: formula 1..4 pulse tiles are daily averages, not night values.
				tile.Value, tile.ValueText = nil, ""
				tile.StateLabel = r.text("monitor.state.waiting_night")
			default:
				tile.Value, tile.ValueText = nil, ""
				tile.StateLabel = r.text("monitor.state.not_yet_today")
			}
		}
		tiles = append(tiles, tile)
	}
	return tiles
}

// deviates reports a tile state outside the usual range (above or below). A
// partial, usual or insufficient tile is never coloured.
func deviates(state string) bool { return state == "above" || state == "below" }

// nightTile reports the monitor measures that come from the night's sleep.
func nightTile(key string) bool {
	switch key {
	case "sleep_duration", "respiratory_rate", "spo2", "wrist_temp", "resting_hr", "hrv":
		return true
	}
	return false
}

func (r renderer) findingName(f ResultFinding) string {
	if len(f.Metrics) > 0 {
		return r.tileLabel(f.Metrics[0])
	}
	return ""
}

func (r renderer) stateWord(direction string) string { return r.text("monitor.state." + direction) }

// weekShiftText is the alert text of a week shift. A rise and a fall have different
// ordinary causes, so each direction has its own words.
func (r renderer) weekShiftText(key, direction string) string {
	return r.text("insight." + key + "." + direction)
}

// findingText renders the fact line and the personal norm of one finding.
func (r renderer) findingText(f ResultFinding) (string, string) {
	short := strings.HasSuffix(f.TextKey, ".short")
	form := "full"
	if short {
		form = "short"
	}
	switch {
	case f.FindingKey == "illness_like":
		var cats []string
		if raw, ok := f.Values["categories"].([]any); ok {
			for _, c := range raw {
				if s, ok := c.(string); ok {
					cats = append(cats, r.text("insight.category."+s))
				}
			}
		}
		return r.text("insight.illness_like."+form, "categories", strings.Join(cats, ", ")), ""
	case f.FindingKey == "recovery_strain":
		return r.text("insight.recovery_strain." + form), ""
	case f.FindingKey == "sleep_debt_3n":
		total, _ := Float(f.Values, "total_min")
		detail := ""
		if med, ok := Float(f.Norm, "median_h"); ok {
			detail = r.text("insight.sleep_debt_3n.usual", "value", Duration(r.lang, med))
		}
		return r.text("insight.sleep_debt_3n."+form, "total", Duration(r.lang, math.Abs(total)/60)), detail
	case IsWeekShift(f.FindingKey):
		// The former alert text, in full on every day it holds.
		return r.weekShiftText(f.FindingKey, f.Direction), ""
	case f.Kind == "trend_positive":
		now, _ := Float(f.Values, "now")
		before, _ := Float(f.Values, "before")
		key := "hrv"
		if len(f.Metrics) > 0 {
			key = f.Metrics[0]
		}
		return r.text("insight."+f.FindingKey+".full", "now", r.valueText(key, now), "before", r.valueText(key, before)), ""
	case f.Kind == "signal":
		detail := ""
		if lo, ok := Float(f.Norm, "usual_low"); ok {
			if hi, ok := Float(f.Norm, "usual_high"); ok && len(f.Metrics) > 0 {
				detail = r.rangeText(f.Metrics[0], lo, hi, true)
			}
		}
		return r.text("insight.signal."+form, "name", r.findingName(f), "state", r.stateWord(f.Direction)), detail
	}
	return "", ""
}

func destination(f ResultFinding) health.DailyInsightDestination {
	for _, m := range f.Metrics {
		if m == "sleep_duration" {
			return health.DailyInsightDestination{Kind: "sleep", ID: "sleep"}
		}
	}
	return health.DailyInsightDestination{Kind: "section", ID: "recovery"}
}

func (r renderer) finding(f ResultFinding, dropKinds map[string]bool) (health.InsightFinding, bool) {
	if dropKinds[f.Kind] {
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

func (r renderer) line(l ResultLine) (health.InsightFinding, bool) {
	var text string
	switch {
	case IsWeekShift(l.FindingKey):
		text = r.weekShiftText(l.FindingKey, l.Direction)
	case l.FindingKey == "recovery_strain":
		text = r.text("insight.chronic.recovery_strain", "days", fmt.Sprint(l.Streak))
	default:
		name := ""
		if len(l.Metrics) > 0 {
			name = r.tileLabel(l.Metrics[0])
		}
		text = r.text("insight.chronic", "name", name, "state", r.stateWord(l.Direction), "days", fmt.Sprint(l.Streak))
	}
	if text == "" {
		return health.InsightFinding{}, false
	}
	return health.InsightFinding{
		Key: l.FindingKey, Kind: l.Kind, Direction: l.Direction, Novelty: "chronic", Text: text,
		Destination: destination(ResultFinding{Metrics: l.Metrics}),
	}, true
}

// droppedKinds are the finding kinds of a stand-in revision that must not be
// shown: the rule is declared by the result (Presentation.StandIn); this only
// compares it with the request-time facts. A stand-in (not the exact revision)
// whose readiness echo differs from the briefing's, or whose live briefing mode
// is one of the declared modes (a rest day suppresses trends), is judged by the
// current briefing, not by the older result.
func droppedKinds(in RenderInput, p StandInRules) map[string]bool {
	res := in.Result
	if res == nil || in.Source == SourceExact {
		return nil
	}
	drop := false
	if p.DropOnReadinessMismatch && res.Verdict.ReadinessEcho != nil && int(math.Round(*res.Verdict.ReadinessEcho)) != in.Readiness {
		drop = true
	}
	if in.Decision != nil && slices.Contains(p.DropModes, in.Decision.Mode) {
		drop = true
	}
	if !drop {
		return nil
	}
	kinds := map[string]bool{}
	for _, k := range p.DropKinds {
		kinds[k] = true
	}
	return kinds
}

// domainTexts gives the line every released-client domain card shows. A domain
// is "as usual" only in the usual state (design section 4.8).
func (r renderer) domainTexts(in RenderInput, dropKinds map[string]bool) map[string]string {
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
		if v, ok := r.finding(f, dropKinds); ok {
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
		default: // shown, omitted, deviation (a tile outside the usual range with no finding)
			line := findings[d.FindingKey]
			if line == "" || d.State == "omitted" || d.State == "deviation" {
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

func tileDomain(key string) string {
	if key == "sleep_duration" {
		return "sleep"
	}
	return "recovery"
}

// Updating is the verdict while the first data of the day is still being
// calculated: a calm status without an assessment or advice.
func Updating(lang string, now time.Time) *health.InsightVerdict {
	r := renderer{c: dbtmetrics.Presentation(), lang: lang}
	return &health.InsightVerdict{State: "updating", DayPart: DayPart(now), Title: r.text("verdict.updating"), Reason: r.text("verdict.reason.updating")}
}

// Render builds the presentation of one revision.
func Render(in RenderInput) *View {
	r := renderer{c: dbtmetrics.Presentation(), lang: in.Lang, daily: in.Result != nil && in.Result.Version >= 1 && in.Result.Version < 5}
	rules := in.rules()
	dropKinds := droppedKinds(in, rules.StandIn)
	part := rules.DayParts.At(in.Now)
	v := &health.InsightVerdict{DayPart: part, State: "ready"}
	if in.Decision != nil {
		v.Mode = in.Decision.Mode
	}
	if !in.NoReadiness {
		readiness := in.Readiness
		v.Readiness = &readiness
	}
	res := in.Result
	view := &View{Verdict: v, DomainTexts: r.domainTexts(in, dropKinds)}
	v.Revision = &health.InsightRevisionInfo{Source: in.Source, InputHash: in.InputHash}
	if res != nil {
		v.Revision.PolicyRev = res.PolicyRev
	}

	if v.Mode == health.InsufficientData {
		v.Title, v.Reason = in.Decision.Label, in.Decision.Reason
		return &View{Verdict: v}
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
	if res != nil && rules.StandIn.SameModeOnly && in.Source != SourceExact && in.Decision != nil && res.Verdict.Mode != in.Decision.Mode {
		staleVerdict = true
	}
	if res != nil {
		view.Monitor = r.monitor(res)
		for _, f := range res.Findings {
			if item, ok := r.finding(f, dropKinds); ok {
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
				if text := r.weekShiftText(o.FindingKey, o.Direction); text != "" {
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
		if wake := in.wakeMin(rules.Night.DefaultWakeMin); nowMin < wake {
			r.night(rules, view, nowMin)
		} else {
			r.preliminary(in, view, rules.Preliminary)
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
	v.Routine = res.Verdict.ReasonKey == "verdict.reason.all_usual"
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
	// A routine daytime suggestion expires in the local evening. Preserve
	// specific precautions, non-routine findings and preliminary guidance.
	if !(v.State == "ready" && v.DayPart == "evening" && v.Routine && v.Mode == "moderate" && v.ReasonFindingKey == "" && res.Verdict.ActionID == "moderate_activity") {
		setAction(res.Verdict.ActionID)
	}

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
	r.recalculatedCaption(in, v)

	return view
}

// recalculatedCaption extends the assessed caption with the time of the last
// recalculation when the revision shown was captured after the assessed one,
// at a different minute, and no update caption already names that time.
func (r renderer) recalculatedCaption(in RenderInput, v *health.InsightVerdict) {
	if v.AssessedLabel == "" || v.UpdateLabel != "" || in.AssessedAt == nil || in.RecalculatedAt == nil ||
		!in.RecalculatedAt.After(*in.AssessedAt) {
		return
	}
	assessed := in.AssessedAt.In(in.Now.Location()).Format("15:04")
	recalculated := in.RecalculatedAt.In(in.Now.Location()).Format("15:04")
	if recalculated == assessed {
		return
	}
	if label := r.text("verdict.assessed_recalculated", "time", assessed, "now", recalculated); label != "" {
		v.AssessedLabel = label
	}
}

// night renders the night before the usual wake time: a title, one line about
// bedtime, no action and no findings. The monitor tiles stay as published; the
// bedtime hint of the evening is stale by now and is dropped.
func (r renderer) night(rules Presentation, view *View, nowMin int) {
	v := view.Verdict
	v.State, v.DayPart, v.Mode = "night", "evening", ""
	v.Title = r.text("verdict.night")
	v.Reason = r.text("verdict.night.calm")
	if rules.Night.PastFromMin != nil && nowMin >= *rules.Night.PastFromMin {
		v.Reason = r.text("verdict.night.late")
	}
	view.Findings, view.Lines, view.Evening = nil, nil, nil
}

// preliminary renders the morning past the usual wake time while the night has
// not arrived: the provisional mode of the result with a "Preliminary" badge
// and a reason that says the night will update it. The mode and its action are
// the ones dbt published (a hard day is never recommended on pulse and HRV
// alone: dbt lowers it to a steady day until the night arrives and the exact
// revision speaks for itself).
func (r renderer) preliminary(in RenderInput, view *View, rules PreliminaryRules) {
	v := view.Verdict
	v.State = "preliminary"
	v.Badge = r.text("verdict.preliminary_badge")
	v.Reason = r.text("verdict.reason.preliminary")
	v.Mode = ""
	if rules.Mode != nil {
		v.Mode = *rules.Mode
		v.Title = r.text("verdict." + v.Mode + "." + v.DayPart)
		if rules.ActionID != nil {
			if t := r.action(*rules.ActionID); t != "" {
				v.Action = &health.InsightAction{ID: *rules.ActionID, Text: t}
			}
		}
	}
	if _, lowered := rules.CapModes[decisionMode(in)]; v.Title == "" && in.Decision != nil && !lowered {
		v.Title = in.Decision.Label
	}
	if v.Title == "" {
		v.Title = r.text("verdict.waiting_sleep")
	}
	if in.AssessedAt != nil {
		v.AssessedAt = in.AssessedAt
		v.AssessedLabel = r.text("verdict.assessed", "time", in.AssessedAt.In(in.Now.Location()).Format("15:04"))
	}
	r.recalculatedCaption(in, v)
}

func decisionMode(in RenderInput) string {
	if in.Decision == nil {
		return ""
	}
	return in.Decision.Mode
}
