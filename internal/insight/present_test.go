package insight

import (
	"encoding/json"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"strconv"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func f64(v float64) *float64 { return &v }

func syntheticResult() *Result {
	echo := 65.0
	return &Result{
		Schema: "insight_day/1", PolicyRev: "rev",
		Verdict: ResultVerdict{State: "ready", Mode: "moderate", ReasonFindingID: "hrv:down", ReasonKey: "verdict.reason.signal", ActionID: "", ReadinessEcho: &echo},
		Monitor: []ResultTile{
			{Key: "hrv", Value: f64(38), Unit: "ms", UsualLow: f64(45), UsualHigh: f64(60), State: "below"},
			{Key: "resting_hr", Value: f64(55), Unit: "bpm", UsualLow: f64(52), UsualHigh: f64(58), State: "usual"},
		},
		Findings: []ResultFinding{{FindingKey: "hrv:down", Kind: "signal", Direction: "down", Metrics: []string{"hrv"}, Novelty: "new", Rank: 1,
			TextKey: "insight.signal", Values: map[string]any{"value": 38.0}, Norm: map[string]any{"low": 45.0, "high": 60.0}}},
		Domains: []ResultDomain{{Key: "recovery", State: "attention", FindingKey: "hrv:down"}},
	}
}

func renderLang(t *testing.T, lang string, src string, res *Result) *View {
	t.Helper()
	loc := time.UTC
	return Render(RenderInput{
		Lang: lang, Now: time.Date(2026, 12, 6, 8, 0, 0, 0, loc), Source: src, InputHash: "h", Result: res,
		Decision:  &health.DailyDecision{ID: "d", Mode: "moderate", Label: "Old label", Reason: "Old reason"},
		Readiness: 65, PastMorningCap: true,
	})
}

func TestRenderExactCarriesReadinessAndRankedFinding(t *testing.T) {
	for _, lang := range []string{"en", "ru", "sr"} {
		v := renderLang(t, lang, SourceExact, syntheticResult())
		if v.Verdict == nil || v.Verdict.Title == "" || v.Verdict.Title == "Old label" {
			t.Fatalf("%s: verdict title from catalog expected, got %+v", lang, v.Verdict)
		}
		if v.Verdict.Readiness == nil || *v.Verdict.Readiness != 65 {
			t.Fatalf("%s: readiness must be the briefing's 65", lang)
		}
		if len(v.Findings) != 1 || v.Findings[0].Text == "" {
			t.Fatalf("%s: one finding expected, got %+v", lang, v.Findings)
		}
		if len(v.Monitor) != 2 {
			t.Fatalf("%s: monitor tiles = %d", lang, len(v.Monitor))
		}
		// The reason never carries the number of the rings, whatever the finding says.
		if strings.Contains(v.Verdict.Reason, "65") || strings.Contains(v.Verdict.Reason, "40") {
			t.Fatalf("%s: reason must not carry ring numbers: %q", lang, v.Verdict.Reason)
		}
	}
}

func TestRenderFallbackHasNoFindingsAndKeepsDecision(t *testing.T) {
	v := renderLang(t, "en", SourceFallback, nil)
	if len(v.Findings) != 0 || len(v.Monitor) != 0 {
		t.Fatalf("fallback must have no findings or tiles: %+v", v)
	}
	if v.Verdict.Reason != "Old reason" || v.Verdict.Revision.Source != SourceFallback {
		t.Fatalf("fallback keeps the decision reason: %+v", v.Verdict)
	}
}

func TestRenderDeliveredDropsPositiveTrendOnReadinessMismatch(t *testing.T) {
	res := syntheticResult()
	res.Findings = append(res.Findings, ResultFinding{FindingKey: "hrv_trend_up_good", Kind: "trend_positive", Direction: "up", Metrics: []string{"hrv"}, Novelty: "new", Rank: 2, Values: map[string]any{"now": 52.0, "before": 44.0}})
	exact := renderLang(t, "en", SourceExact, res)
	stale := Render(RenderInput{Lang: "en", Now: time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC), Source: SourceDelivered, Result: res,
		Decision: &health.DailyDecision{Mode: "moderate"}, Readiness: 40, PastMorningCap: true})
	count := func(v *View) int {
		n := 0
		for _, f := range v.Findings {
			if f.Kind == "trend_positive" {
				n++
			}
		}
		return n
	}
	if count(exact) != 1 || count(stale) != 0 {
		t.Fatalf("positive trend exact=%d stale=%d, want 1 and 0", count(exact), count(stale))
	}
}

func TestRenderDeliveredOfAnotherModeKeepsBriefingVerdict(t *testing.T) {
	res := syntheticResult()
	res.Verdict.Mode = "push_hard"
	pending := Render(RenderInput{Lang: "en", Now: time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC), Source: SourceDelivered, Result: res,
		Decision:  &health.DailyDecision{ID: "d", Mode: "rest", Label: "Old label", Reason: "Rest reason"},
		Readiness: 65, PastMorningCap: true})
	hard := Render(RenderInput{Lang: "en", Now: time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC), Source: SourceDelivered, Result: res,
		Decision: &health.DailyDecision{Mode: "push_hard"}, Readiness: 65, PastMorningCap: true})
	if pending.Verdict.Mode != "rest" || pending.Verdict.Title == hard.Verdict.Title {
		t.Fatalf("a push_hard headline must not stand on a rest day: %+v vs %+v", pending.Verdict, hard.Verdict)
	}
	if pending.Verdict.Reason != "Rest reason" {
		t.Fatalf("reason must be the briefing's: %q", pending.Verdict.Reason)
	}
	if a := pending.Verdict.Action; a != nil && hard.Verdict.Action != nil && a.ID == hard.Verdict.Action.ID {
		t.Fatalf("action of the delivered mode leaked: %+v", a)
	}
	// Exact revision of the same mode still speaks for itself.
	exact := renderLang(t, "en", SourceExact, syntheticResult())
	if exact.Verdict.Reason == "Old reason" {
		t.Fatal("exact revision lost its own reason")
	}
}

func TestRenderMissingPulseNeutralWhenWatchSynced(t *testing.T) {
	res := syntheticResult()
	res.Verdict.State = "stale_watch"
	in := RenderInput{Lang: "en", Now: time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC), Source: SourceExact, Result: res,
		Decision: &health.DailyDecision{Mode: "moderate"}, Readiness: 65, PastMorningCap: true}
	recent := Render(in)
	in.WatchSilent = true
	silent := Render(in)
	if recent.Verdict.State != "no_measurements" || silent.Verdict.State != "stale_watch" || recent.Verdict.Title == silent.Verdict.Title {
		t.Fatalf("recent=%+v silent=%+v", recent.Verdict, silent.Verdict)
	}
}

func TestInputsPointRoundTripAndSameDaySampleOrder(t *testing.T) {
	in := &Inputs{Date: "2026-06-15", PolicyRev: "p", IllnessConfidence: "none",
		Series: map[string][]Point{"wrist_temp": {{"2026-06-14", 36.9}, {"2026-06-14", 36.1}, {"2026-06-13", 36.4}}},
	}
	raw, err := in.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	var back Inputs
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("a stored receipt must decode: %v", err)
	}
	got := back.Series["wrist_temp"]
	// Time order of the writer is kept within a day: the last sample (36.1) is the
	// one dbt keeps, not the maximum.
	if len(got) != 3 || got[0].Date != "2026-06-13" || got[1].Value != 36.9 || got[2].Value != 36.1 {
		t.Fatalf("round trip / order: %+v", got)
	}
}

func trendResult() *Result {
	res := syntheticResult()
	res.Findings = append(res.Findings, ResultFinding{FindingKey: "hrv_trend_up_good", Kind: "trend_positive", Direction: "up", Metrics: []string{"hrv"},
		Novelty: "new", Rank: 2, Values: map[string]any{"now": 52.0, "before": 44.0}})
	res.Domains = []ResultDomain{{Key: "recovery", State: "shown", FindingKey: "hrv_trend_up_good"}}
	return res
}

func TestStandInDropsTrendOnSuppressedMode(t *testing.T) {
	res := trendResult()
	in := RenderInput{Lang: "en", Now: time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC), Source: SourceDelivered, Result: res,
		Decision: &health.DailyDecision{Mode: "rest"}, Readiness: 65, PastMorningCap: true}
	v := Render(in)
	for _, f := range v.Findings {
		if f.Kind == "trend_positive" {
			t.Fatalf("a rest-day stand-in must not carry the positive trend: %+v", f)
		}
	}
	if strings.Contains(v.DomainTexts["recovery"], "52") {
		t.Fatalf("domain text must apply the same filter: %q", v.DomainTexts["recovery"])
	}
	in.Source, in.Decision = SourceExact, &health.DailyDecision{Mode: "moderate"}
	if exact := Render(in); len(exact.Findings) != 2 {
		t.Fatalf("an exact revision keeps its findings: %+v", exact.Findings)
	}
}

func TestDomainTextAppliesReadinessEchoFilter(t *testing.T) {
	res := trendResult()
	echo := 80.0
	res.Verdict.ReadinessEcho = &echo
	v := Render(RenderInput{Lang: "en", Now: time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC), Source: SourceDelivered, Result: res,
		Decision: &health.DailyDecision{Mode: "moderate"}, Readiness: 65, PastMorningCap: true})
	if strings.Contains(v.DomainTexts["recovery"], "52") {
		t.Fatalf("echo mismatch must hide the trend in the domain text: %q", v.DomainTexts["recovery"])
	}
}

func TestWristTempFindingBoundsAreAbsolute(t *testing.T) {
	res := syntheticResult()
	res.Findings = []ResultFinding{{FindingKey: "wrist_temp_above", Kind: "signal", Direction: "above", Metrics: []string{"wrist_temp"}, Novelty: "new", Rank: 1,
		Norm: map[string]any{"usual_low": 35.6, "usual_high": 36.0}}}
	v := renderLang(t, "en", SourceExact, res)
	d := v.Findings[0].Detail
	if !strings.Contains(d, "35.6–36.0 °C") || strings.Contains(d, "+") {
		t.Fatalf("bounds must be absolute °C values: %q", d)
	}
}

func TestEveningHintSurvivesNoMeasurements(t *testing.T) {
	res := syntheticResult()
	res.Verdict.State = "stale_watch"
	res.Evening = &ResultEvening{WakeMin: 450, BedtimeMin: 1380}
	v := Render(RenderInput{Lang: "en", Now: time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC), Source: SourceExact, Result: res,
		Decision: &health.DailyDecision{Mode: "moderate"}, Readiness: 65, PastMorningCap: true})
	if v.Verdict.State != "no_measurements" || v.Evening == nil || v.Evening.Bedtime != "23:00" {
		t.Fatalf("bedtime hint must survive: %+v %+v", v.Verdict, v.Evening)
	}
}

func TestMonitorRangeNamesTheUnitOnce(t *testing.T) {
	r := renderer{lang: "ru", c: dbtmetrics.Presentation()}
	cases := map[string]string{
		r.rangeText("resting_hr", 52, 58, false):       "52–58 уд/мин",
		r.rangeText("wrist_temp", 35.6, 36.2, false):   "35,6–36,2 °C",
		r.rangeText("wrist_temp", 35.6, 36.2, true):    "35,6–36,2 °C",
		r.rangeText("spo2", 95, 98, false):             "95–98 %",
		r.rangeText("sleep_duration", 6.9, 8.2, false): "6 ч 54 мин–8 ч 12 мин",
	}
	for got, want := range cases {
		if !strings.HasSuffix(got, want) {
			t.Errorf("range %q, want suffix %q", got, want)
		}
	}
}

func TestMonitorTileWithoutTodayValueShowsTheLatestDay(t *testing.T) {
	res := syntheticResult()
	res.Monitor = append(res.Monitor,
		ResultTile{Key: "sleep_duration", Unit: "h", State: "usual"},
		ResultTile{Key: "spo2", Unit: "%", State: "insufficient", StateReason: "no_value_today"})
	for i := range res.Monitor {
		switch res.Monitor[i].Key {
		case "sleep_duration", "resting_hr":
			v := 8.07
			lo, hi := 7.0, 9.0
			res.Monitor[i].Value, res.Monitor[i].State, res.Monitor[i].StateReason = &v, "insufficient", "no_value_today"
			res.Monitor[i].AsOf, res.Monitor[i].UsualLow, res.Monitor[i].UsualHigh = "2026-12-06", &lo, &hi
		}
	}
	v := renderLang(t, "ru", SourceExact, res)
	seen := 0
	for _, tile := range v.Monitor {
		switch tile.Key {
		case "sleep_duration", "resting_hr":
			seen++
			if tile.Value == nil || tile.ValueText == "" || tile.StateLabel != "данные за 6 дек" || tile.RangeText != "" {
				t.Fatalf("tile must show the latest day with its date: %+v", tile)
			}
		case "spo2":
			seen++
			if tile.Value != nil || tile.StateLabel != "ждём данные за ночь" {
				t.Fatalf("a night tile with no earlier value waits for the night: %+v", tile)
			}
		}
	}
	if seen != 3 {
		t.Fatalf("saw %d tiles, want 3", seen)
	}
}

// Colour of a tile: the bad direction is adverse (warning), the good direction
// favorable (good colour), and a metric without a good direction (a target band:
// breathing, wrist temperature, sleep) stays neutral, as do usual, insufficient
// and partial tiles.
func TestMonitorTileFavorableAndAdverse(t *testing.T) {
	res := syntheticResult()
	res.Monitor = []ResultTile{
		{Key: "resting_hr", Value: f64(50), State: "below"},       // lower is better
		{Key: "hrv", Value: f64(70), State: "above"},              // higher is better
		{Key: "spo2", Value: f64(93), State: "below"},             // adverse
		{Key: "respiratory_rate", Value: f64(12), State: "below"}, // target band
		{Key: "wrist_temp", Value: f64(36.5), State: "above"},     // adverse, never favorable
		{Key: "sleep_duration", Value: f64(9.5), State: "above"},  // target band
	}
	want := map[string][2]bool{ // adverse, favorable
		"resting_hr": {false, true}, "hrv": {false, true}, "spo2": {true, false},
		"respiratory_rate": {false, false}, "wrist_temp": {true, false}, "sleep_duration": {false, false},
	}
	check := func(name string, v *View, want map[string][2]bool) {
		t.Helper()
		for _, tile := range v.Monitor {
			if got := [2]bool{tile.Adverse, tile.Favorable}; got != want[tile.Key] {
				t.Errorf("%s %s: adverse/favorable %v, want %v", name, tile.Key, got, want[tile.Key])
			}
		}
	}
	check("deviations", renderLang(t, "en", SourceExact, res), want)
	// the bad direction of resting heart rate and HRV is adverse, not favorable
	res.Monitor[0].State, res.Monitor[1].State = "above", "below"
	check("bad direction", renderLang(t, "en", SourceExact, res), map[string][2]bool{
		"resting_hr": {true, false}, "hrv": {true, false}, "spo2": {true, false},
		"respiratory_rate": {false, false}, "wrist_temp": {true, false}, "sleep_duration": {false, false},
	})
	for _, state := range []string{"usual", "insufficient", "partial"} {
		for i := range res.Monitor {
			res.Monitor[i].State = state
		}
		check(state, renderLang(t, "en", SourceExact, res), map[string][2]bool{})
	}
}

// A partial tile (insight_day/4: today's resting heart rate or HRV, still refined
// during the day) keeps its number and usual range, says "partial day so far"
// and carries no colour.
func TestMonitorPartialTileShowsTheNumberWithoutVerdict(t *testing.T) {
	res := syntheticResult()
	res.Schema, res.Version = "insight_day/4", 4
	res.Monitor = []ResultTile{
		{Key: "resting_hr", Value: f64(57), UsualLow: f64(64), UsualHigh: f64(70), State: "partial", StateReason: "partial_day", AsOf: "2026-12-06"},
		{Key: "hrv", Value: f64(47), State: "partial", StateReason: "partial_day", AsOf: "2026-12-06"},
	}
	labels := map[string]string{"en": "partial day so far", "ru": "за неполный день", "sr": "za nepotpun dan"}
	for lang, label := range labels {
		v := renderLang(t, lang, SourceExact, res)
		for _, tile := range v.Monitor {
			if tile.State != "partial" || tile.StateLabel != label || tile.Value == nil || tile.ValueText == "" {
				t.Fatalf("%s %s: partial tile %+v", lang, tile.Key, tile)
			}
			if tile.Adverse || tile.Favorable {
				t.Fatalf("%s %s: a partial tile is not coloured: %+v", lang, tile.Key, tile)
			}
		}
		if rhr := v.Monitor[0]; rhr.RangeText == "" || rhr.UsualLow == nil {
			t.Fatalf("%s: the usual range stays for context: %+v", lang, rhr)
		}
	}
}

// insight_day/5: the night of today before the noon commitment is a preliminary night. The state stays
// "partial" (no new wire state); the label says "preliminary", the value and the range stay, no colour.
func TestMonitorProvisionalNightTileSaysPreliminary(t *testing.T) {
	res := syntheticResult()
	res.Schema, res.Version = "insight_day/5", 5
	res.Monitor = []ResultTile{
		{Key: "resting_hr", Value: f64(57), UsualLow: f64(54), UsualHigh: f64(58), State: "partial", StateReason: "provisional_night", AsOf: "2026-12-06"},
		{Key: "hrv", Value: f64(47), State: "partial", StateReason: "provisional_night", AsOf: "2026-12-06"},
	}
	labels := map[string]string{"en": "preliminary night data", "ru": "предварительные данные за ночь", "sr": "preliminarni podaci za noć"}
	for lang, label := range labels {
		v := renderLang(t, lang, SourceExact, res)
		for _, tile := range v.Monitor {
			if tile.State != "partial" || tile.StateLabel != label || tile.Value == nil || tile.Adverse || tile.Favorable {
				t.Fatalf("%s %s: provisional tile %+v", lang, tile.Key, tile)
			}
		}
	}
}

// No night today: the tile shows the latest night value with its date (rule 4), never 0.
func TestMonitorNoNightTodayShowsLatestNightWithDate(t *testing.T) {
	res := syntheticResult()
	res.Schema, res.Version = "insight_day/5", 5
	res.Monitor = []ResultTile{
		{Key: "resting_hr", Value: f64(55), State: "insufficient", StateReason: "no_value_today", AsOf: "2026-12-05"},
		{Key: "hrv", State: "insufficient", StateReason: "no_value_today"},
	}
	v := renderLang(t, "en", SourceExact, res)
	if got := v.Monitor[0]; got.Value == nil || *got.Value != 55 || got.StateLabel != "data for Dec 5" {
		t.Fatalf("latest night with its date: %+v", got)
	}
	if got := v.Monitor[1]; got.Value != nil || got.StateLabel != "waiting for last night's data" {
		t.Fatalf("no night at all: %+v", got)
	}
}

// Formula 4 pulse tiles are daily averages: an empty one keeps the plain "no measurement today" text.
func TestMonitorNoValueTodayFormula4KeepsDailyLabel(t *testing.T) {
	res := syntheticResult()
	res.Schema, res.Version = "insight_day/4", 4
	res.Monitor = []ResultTile{{Key: "hrv", State: "insufficient", StateReason: "no_value_today"}}
	v := renderLang(t, "en", SourceExact, res)
	if got := v.Monitor[0]; got.Value != nil || got.StateLabel == "waiting for last night's data" || got.StateLabel == "" {
		t.Fatalf("formula 4 empty tile: %+v", got)
	}
}

func TestShortDate(t *testing.T) {
	for _, c := range []struct{ lang, want string }{{"ru", "6 дек"}, {"en", "Dec 6"}, {"sr", "6. dec"}, {"de", "Dec 6"}} {
		if got := ShortDate(c.lang, "2026-12-06"); got != c.want {
			t.Errorf("%s: %q, want %q", c.lang, got, c.want)
		}
	}
	if ShortDate("ru", "") != "" {
		t.Error("empty day must give empty text")
	}
}

func intp(v int) *int { return &v }

// noNightResult is what dbt publishes before the night arrives: waiting_sleep
// with a provisional mode from pulse, HRV and energy.
func noNightResult(mode string) *Result {
	res := syntheticResult()
	res.Verdict = ResultVerdict{State: "waiting_sleep", Mode: mode, ReasonKey: "verdict.reason.no_night", ActionID: dbtmetrics.Presentation().InsightPolicy.ModeActions[mode]}
	return res
}

func noNightInput(lang string, at time.Time, mode string) RenderInput {
	return RenderInput{Lang: lang, Now: at, Source: SourceExact, InputHash: "h", Result: noNightResult(mode),
		Decision: &health.DailyDecision{ID: "d", Mode: mode, Label: "Old label", Reason: "Old reason"}, Readiness: 93,
		TypicalWakeMin: intp(7 * 60)}
}

func TestNightBeforeWakeTellsToSleep(t *testing.T) {
	at := time.Date(2026, 12, 7, 1, 33, 0, 0, time.UTC)
	in := noNightInput("ru", at, "push_hard")
	in.Result.Evening = &ResultEvening{WakeMin: 420, BedtimeMin: 23 * 60}
	v := Render(in)
	if v.Verdict.State != "night" || v.Verdict.DayPart != "evening" || v.Verdict.Title != "🌙 Пора спать" {
		t.Fatalf("night verdict: %+v", v.Verdict)
	}
	if v.Verdict.Reason != "Уже поздно — постарайся лечь сейчас." {
		t.Fatalf("past bedtime reason: %q", v.Verdict.Reason)
	}
	if v.Verdict.Action != nil || len(v.Findings) != 0 || len(v.Lines) != 0 || v.Evening != nil || v.Verdict.Mode != "" || v.Verdict.Badge != "" {
		t.Fatalf("night has no action, findings, mode or bedtime hint: %+v %+v %+v", v.Verdict, v.Findings, v.Evening)
	}
	if len(v.Monitor) != 2 {
		t.Fatalf("monitor tiles stay as published: %+v", v.Monitor)
	}
}

func TestNightBeforeBedtimeIsNeutral(t *testing.T) {
	// Late sleeper: wake 10:00, need 8 h, so bedtime 02:00; at 01:33 it is not late yet.
	in := noNightInput("ru", time.Date(2026, 12, 7, 1, 33, 0, 0, time.UTC), "moderate")
	in.TypicalWakeMin, in.SleepNeedH = intp(600), f64(8)
	if v := Render(in); v.Verdict.State != "night" || v.Verdict.Reason != "Хороший сон — основа завтрашнего дня." {
		t.Fatalf("before bedtime: %+v", v.Verdict)
	}
	// Past the derived bedtime it is late.
	in.Now = time.Date(2026, 12, 7, 2, 10, 0, 0, time.UTC)
	if v := Render(in); v.Verdict.Reason != "Уже поздно — постарайся лечь сейчас." {
		t.Fatalf("past derived bedtime: %+v", v.Verdict)
	}
	// Without any bedtime the line is neutral.
	in.SleepNeedH = nil
	if v := Render(in); v.Verdict.Reason != "Хороший сон — основа завтрашнего дня." {
		t.Fatalf("no bedtime: %+v", v.Verdict)
	}
}

func TestWakeFallsBackToMorningReportThenSeven(t *testing.T) {
	in := noNightInput("en", time.Date(2026, 12, 7, 7, 30, 0, 0, time.UTC), "moderate")
	in.TypicalWakeMin, in.MorningReportMin = nil, intp(8*60)
	if v := Render(in); v.Verdict.State != "night" {
		t.Fatalf("before the morning report hour it is night: %+v", v.Verdict)
	}
	in.MorningReportMin = nil
	if v := Render(in); v.Verdict.State != "preliminary" {
		t.Fatalf("past 07:00 without settings it is preliminary: %+v", v.Verdict)
	}
}

func TestPreliminaryAfterWakeByMode(t *testing.T) {
	at := time.Date(2026, 12, 7, 8, 30, 0, 0, time.UTC)
	policy := dbtmetrics.Presentation().InsightPolicy
	for _, mode := range []string{"push_hard", "moderate", "active_recovery", "rest"} {
		v := Render(noNightInput("ru", at, mode))
		shown := mode
		if mode == "push_hard" {
			shown = "moderate"
		}
		r := renderer{c: dbtmetrics.Presentation(), lang: "ru"}
		if v.Verdict.State != "preliminary" || v.Verdict.Badge != "Предварительно" || v.Verdict.Mode != shown ||
			v.Verdict.Title != r.text("verdict."+shown+".morning") {
			t.Fatalf("%s: %+v", mode, v.Verdict)
		}
		if v.Verdict.Reason != "Пока оценка основана на доступных измерениях. Она обновится, когда поступят данные о сне." {
			t.Fatalf("%s: reason %q", mode, v.Verdict.Reason)
		}
		if v.Verdict.Action == nil || v.Verdict.Action.ID != policy.ModeActions[shown] || v.Verdict.Action.ID == "keep_intensity" {
			t.Fatalf("%s: action %+v", mode, v.Verdict.Action)
		}
	}
}

func TestWaitingAfterMorningCapKeepsVerdictFromDecision(t *testing.T) {
	in := noNightInput("ru", time.Date(2026, 12, 7, 11, 30, 0, 0, time.UTC), "rest")
	in.PastMorningCap = true
	v := Render(in)
	if v.Verdict.State != "ready" || v.Verdict.Title != "Сегодня день отдыха" || v.Verdict.Reason != "Данных сна за ночь нет, оценка по пульсу и энергии." || v.Verdict.Badge != "" {
		t.Fatalf("after the cap: %+v", v.Verdict)
	}
}

func TestStaleWatchUnchangedAtNight(t *testing.T) {
	in := noNightInput("en", time.Date(2026, 12, 7, 1, 33, 0, 0, time.UTC), "moderate")
	in.Result.Verdict.State = "stale_watch"
	in.WatchSilent = true
	if v := Render(in); v.Verdict.State != "stale_watch" {
		t.Fatalf("stale watch: %+v", v.Verdict)
	}
}

func TestNightAndPreliminaryTextsInEveryLanguage(t *testing.T) {
	for _, lang := range dbtmetrics.PresentationLanguages {
		for _, at := range []time.Time{time.Date(2026, 12, 7, 1, 33, 0, 0, time.UTC), time.Date(2026, 12, 7, 0, 10, 0, 0, time.UTC)} {
			in := noNightInput(lang, at, "push_hard")
			in.SleepNeedH = f64(8)
			v := Render(in)
			if v.Verdict.State != "night" || v.Verdict.Title == "" || v.Verdict.Reason == "" {
				t.Fatalf("%s night: %+v", lang, v.Verdict)
			}
		}
		for _, mode := range []string{"push_hard", "moderate", "active_recovery", "rest"} {
			v := Render(noNightInput(lang, time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC), mode))
			if v.Verdict.State != "preliminary" || v.Verdict.Title == "" || v.Verdict.Reason == "" || v.Verdict.Badge == "" ||
				v.Verdict.Action == nil || v.Verdict.Action.Text == "" {
				t.Fatalf("%s %s preliminary: %+v", lang, mode, v.Verdict)
			}
		}
	}
}

func TestWeekShiftFindingsRenderAsAlertsInEveryLanguage(t *testing.T) {
	want := map[string][2]string{
		"en": {"Your breathing rate is well outside your usual.", "Your wrist temperature is well outside your usual."},
		"ru": {"Частота дыхания заметно отличается от обычной.", "Температура запястья заметно отличается от обычной."},
		"sr": {"Frekvencija disanja je primetno drugačija nego obično.", "Temperatura zgloba je primetno drugačija nego obično."},
	}
	for lang, texts := range want {
		res := syntheticResult()
		res.Verdict.ReasonFindingID, res.Verdict.ReasonKey = "respiratory_rate_week_shift", "verdict.reason.respiratory_rate_week_shift"
		res.Findings = []ResultFinding{
			{FindingKey: "respiratory_rate_week_shift", Kind: "multiday", Direction: "above", Metrics: []string{"respiratory_rate"}, Novelty: "repeat", Rank: 1,
				TextKey: "insight.respiratory_rate_week_shift.short", Action: "easy_day"},
		}
		res.Lines = []ResultLine{{FindingKey: "wrist_temp_week_shift", Kind: "multiday", Direction: "below", Metrics: []string{"wrist_temp"}, Novelty: "chronic", Streak: 5}}
		v := renderLang(t, lang, SourceExact, res)
		alerts := v.Alerts()
		if len(alerts) != 2 {
			t.Fatalf("%s: alerts = %+v", lang, alerts)
		}
		// The text is the full alert text on every day, even for a repeat and a chronic line.
		if alerts[0].Metric != "respiratory_rate" || !strings.HasPrefix(alerts[0].Text, texts[0]) || alerts[0].Severity != "warning" {
			t.Fatalf("%s: first alert = %+v", lang, alerts[0])
		}
		if alerts[1].Metric != "wrist_temperature" || !strings.HasPrefix(alerts[1].Text, texts[1]) {
			t.Fatalf("%s: second alert = %+v", lang, alerts[1])
		}
		if v.Verdict.Reason == "" || strings.Contains(v.Verdict.Reason, "{") {
			t.Fatalf("%s: reason = %q", lang, v.Verdict.Reason)
		}
	}
	// A week shift the card limit omitted is still an alert.
	res := syntheticResult()
	res.Findings, res.Lines = nil, nil
	res.Omitted = []ResultOmitted{{FindingKey: "wrist_temp_week_shift", Kind: "multiday", Direction: "above"}, {FindingKey: "hrv_below", Kind: "signal", Direction: "below"}}
	omitted := renderLang(t, "en", SourceExact, res).Alerts()
	if len(omitted) != 1 || omitted[0].Metric != "wrist_temperature" || !strings.HasPrefix(omitted[0].Text, want["en"][1]) {
		t.Fatalf("omitted week shift alerts = %+v", omitted)
	}
	if (*View)(nil).Alerts() != nil {
		t.Fatal("nil view must have no alerts")
	}
	other := &View{Findings: []health.InsightFinding{{Key: "hrv_below", Text: "x"}}}
	if len(other.Alerts()) != 0 {
		t.Fatalf("other findings are not alerts: %+v", other.Alerts())
	}
}

func TestAssessedCaptionNamesTheLastRecalculation(t *testing.T) {
	at := func(h, m int) *time.Time { v := time.Date(2026, 12, 6, h, m, 0, 0, time.UTC); return &v }
	render := func(lang string, delivered *Delivered, recalculated *time.Time) *health.InsightVerdict {
		return Render(RenderInput{
			Lang: lang, Now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), Source: SourceExact, InputHash: "h", Result: syntheticResult(),
			Decision:  &health.DailyDecision{ID: "d", Mode: "moderate", Label: "Old label", Reason: "Old reason"},
			Readiness: 65, PastMorningCap: true, Delivered: delivered, UpdatedAt: recalculated,
			AssessedAt: at(7, 45), RecalculatedAt: recalculated,
		}).Verdict
	}
	same := &Delivered{Mode: "moderate", ReasonFindingID: "hrv:down"}
	want := map[string]string{
		"en": "Morning assessment · 07:45 · recalculated at 11:20",
		"ru": "Утренняя оценка · 07:45 · пересчитано в 11:20",
		"sr": "Jutarnja procena · 07:45 · ponovo izračunato u 11:20",
	}
	for lang, label := range want {
		if v := render(lang, same, at(11, 20)); v.AssessedLabel != label || v.UpdateLabel != "" {
			t.Errorf("%s: got %q / %q, want %q", lang, v.AssessedLabel, v.UpdateLabel, label)
		}
	}
	// Same minute, or no later capture: the plain morning caption.
	for _, rc := range []*time.Time{nil, at(7, 45), at(7, 0)} {
		if v := render("en", same, rc); v.AssessedLabel != "Morning assessment · 07:45" {
			t.Errorf("recalculated %v: got %q", rc, v.AssessedLabel)
		}
	}
	// The update caption already names the time: the assessed one stays plain.
	other := &Delivered{Mode: "rest", ReasonFindingID: "hrv:down"}
	if v := render("en", other, at(11, 20)); v.AssessedLabel != "Morning assessment · 07:45" || v.UpdateLabel == "" {
		t.Errorf("with an update: got %q / %q", v.AssessedLabel, v.UpdateLabel)
	}
}

func TestMonitorLabelsFollowFormulaVersion(t *testing.T) {
	for version, want := range map[int]string{4: "Resting HR", 5: "Heart rate during sleep"} {
		res := syntheticResult()
		res.Schema, res.Version = "insight_day/"+strconv.Itoa(version), version
		res.Monitor = []ResultTile{{Key: "resting_hr", Value: f64(57), State: "usual", AsOf: "2026-12-06"}}
		v := renderLang(t, "en", SourceExact, res)
		if len(v.Monitor) != 1 || v.Monitor[0].Label != want {
			t.Errorf("formula %d: label %+v, want %q", version, v.Monitor, want)
		}
	}
}

func TestRenderInsufficientDataSuppressesOldAction(t *testing.T) {
	d := &health.DailyDecision{Mode: health.InsufficientData, Label: "Insufficient data", Reason: "Missing recent observations"}
	for _, src := range []string{SourceExact, SourceDelivered} {
		v := Render(RenderInput{Lang: "en", Decision: d, Source: src, Result: syntheticResult(), NoReadiness: true}).Verdict
		if v.Action != nil || v.Mode != d.Mode || v.Title != d.Label || v.Reason != d.Reason {
			t.Fatalf("%+v", v)
		}
	}
}
