package insight

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
	"health-receiver/internal/testdb"
)

// Parity of the dbt-driven verdict presentation (insight_day/3) with the
// presenter as it was before (present_oracle_test.go): same visible output for
// every combination of result, revision source, live briefing and clock.
//
// The /3 path reads a Presentation block. TestPresentationParityLegacyBlock
// feeds it the block LegacyPresentation derives (no database); the DB test
// feeds it the block the dbt macro insight_presentation_v1 computes on
// PostgreSQL, which also pins the macro to the Go derivation.

type parityCase struct {
	state        string // result verdict state
	source       string
	noResult     bool
	resMode      string
	resAction    string
	decisionMode string // "" = no decision
	readiness    int
	echo         *float64
	wake         *int
	need         *float64
	evening      *ResultEvening
	reportMin    *int
	now          time.Time
	pastCap      bool
	watchSilent  bool
	trend        bool
	delivered    bool
}

func (c parityCase) result() *Result {
	if c.noResult {
		return nil
	}
	res := syntheticResult()
	res.Schema, res.Version = "insight_day/2", 2
	res.Verdict.State, res.Verdict.Mode, res.Verdict.ActionID, res.Verdict.ReadinessEcho = c.state, c.resMode, c.resAction, c.echo
	if c.trend {
		res.Findings = append(res.Findings, ResultFinding{FindingKey: "hrv_trend_up_good", Kind: "trend_positive", Direction: "up",
			Metrics: []string{"hrv"}, Novelty: "new", Rank: 2, Values: map[string]any{"now": 52.0, "before": 44.0}})
	}
	res.Evening = c.evening
	return res
}

func (c parityCase) input(res *Result) RenderInput {
	in := RenderInput{Lang: "en", Now: c.now, Source: c.source, InputHash: "h", Result: res, Readiness: c.readiness,
		PastMorningCap: c.pastCap, WatchSilent: c.watchSilent, TypicalWakeMin: c.wake, SleepNeedH: c.need, MorningReportMin: c.reportMin}
	if c.decisionMode != "" {
		in.Decision = &health.DailyDecision{ID: "d", Mode: c.decisionMode, Label: "Label " + c.decisionMode, Reason: "Reason " + c.decisionMode}
	}
	if c.delivered {
		at := c.now.Add(-time.Hour)
		in.Delivered = &Delivered{Mode: "rest", ReasonFindingID: "other"}
		in.UpdatedAt, in.UpdateReason, in.AssessedAt = &at, "sleep_corrected", &at
	}
	return in
}

func clock(h, m int) time.Time { return time.Date(2026, 12, 7, h, m, 0, 0, time.UTC) }

// decisionGrid varies everything the verdict decisions depend on except the
// clock-driven night text.
func decisionGrid() []parityCase {
	var out []parityCase
	echo := func(v float64) *float64 { return &v }
	evening := &ResultEvening{WakeMin: 420, BedtimeMin: 1365, SleepNeedH: 8, Basis: "goal"}
	for _, state := range []string{"ready", "waiting_sleep", "stale_watch"} {
		for _, src := range []string{SourceExact, SourceDelivered, SourceFallback} {
			for _, resMode := range []string{"push_hard", "moderate", "active_recovery", "rest", "unknown"} {
				for _, action := range []string{"", "none", "easy_day"} {
					for _, dec := range []string{"", "push_hard", "moderate", "rest", "active_recovery"} {
						for _, e := range []*float64{nil, echo(65), echo(40)} {
							for _, hm := range [][2]int{{8, 0}, {11, 59}, {12, 0}, {18, 59}, {19, 0}, {2, 0}} {
								for _, silent := range []bool{false, true} {
									c := parityCase{state: state, source: src, noResult: src == SourceFallback, resMode: resMode, resAction: action,
										decisionMode: dec, readiness: 65, echo: e, wake: intp(420), need: echo(8), evening: evening,
										now: clock(hm[0], hm[1]), pastCap: hm[0] != 8, watchSilent: silent, trend: true, delivered: src != SourceExact}
									out = append(out, c)
								}
							}
						}
					}
				}
			}
		}
	}
	return out
}

// nightGrid varies the receipt fields behind the bedtime text across the clock.
func nightGrid() []parityCase {
	var out []parityCase
	need := func(v float64) *float64 { return &v }
	type fixture struct {
		wake    *int
		need    *float64
		evening *ResultEvening
	}
	fixtures := []fixture{
		{nil, nil, nil},
		{nil, need(8), nil},
		{intp(420), nil, nil},
		{intp(420), need(8), nil}, // bedtime 23:00, before midnight
		{intp(420), need(8), &ResultEvening{WakeMin: 420, BedtimeMin: 1365, SleepNeedH: 8, Basis: "goal"}}, // 22:45
		{intp(480), need(5), nil}, // bedtime 03:00, after midnight
		{intp(480), need(5), &ResultEvening{WakeMin: 480, BedtimeMin: 165, SleepNeedH: 5, Basis: "usual"}},
		{intp(0), need(0.5), nil},     // wake at midnight
		{intp(360), need(7.025), nil}, // fractional minutes of need
		{intp(480), need(5.025), nil}, // a bedtime after midnight with half a minute of need
		{intp(480), need(5.0083), nil},
	}
	for _, f := range fixtures {
		for _, report := range []*int{nil, intp(540)} {
			for _, mode := range []string{"moderate", "push_hard"} {
				for h := 0; h < 24; h++ {
					for _, m := range []int{0, 14, 15, 29, 30, 44, 45, 57, 58, 59} {
						out = append(out, parityCase{state: "waiting_sleep", source: SourceExact, resMode: mode, resAction: "none",
							decisionMode: "moderate", readiness: 65, wake: f.wake, need: f.need, evening: f.evening, reportMin: report,
							now: clock(h, m)})
					}
				}
			}
		}
	}
	return out
}

// compareParity renders every case with the previous presenter and with both
// current paths and returns how often each visible state was reached.
func compareParity(t *testing.T, cases []parityCase, presentation func(c parityCase, in RenderInput) Presentation) map[string]int {
	t.Helper()
	failed := 0
	reached := map[string]int{}
	for i, c := range cases {
		res := c.result()
		old := oracleRender(c.input(res))
		// The /3 path: the same result carrying the dbt block.
		in := c.input(res)
		if res != nil {
			r3 := *res
			p := presentation(c, c.input(res))
			r3.Schema, r3.Version, r3.Presentation = "insight_day/3", 3, &p
			in.Result = &r3
		}
		got := Render(in)
		reached[old.Verdict.State+"/"+old.Verdict.Mode+"/"+old.Verdict.Reason]++
		reached[old.Verdict.State]++
		// The same result without a block (a /2 result still delivered): the Go fallback.
		legacy := Render(c.input(res))
		if !reflect.DeepEqual(old, got) || !reflect.DeepEqual(old, legacy) {
			failed++
			if failed <= 5 {
				t.Errorf("case %d %+v at %s\n old    %+v\n /3     %+v\n legacy %+v", i, c, c.now.Format("15:04"), old.Verdict, got.Verdict, legacy.Verdict)
			}
		}
	}
	if failed > 0 {
		t.Fatalf("%d of %d cases differ from the previous presenter", failed, len(cases))
	}
	return reached
}

// wantReached fails when the grid never produced a visible state the parity
// is meant to cover.
func wantReached(t *testing.T, reached map[string]int, states ...string) {
	t.Helper()
	for _, s := range states {
		if reached[s] == 0 {
			t.Errorf("the grid never reached the %q verdict state", s)
		}
	}
}

func legacyBlock(c parityCase, in RenderInput) Presentation { return LegacyPresentation(in) }

func TestPresentationParityLegacyBlockDecisions(t *testing.T) {
	wantReached(t, compareParity(t, decisionGrid(), legacyBlock), "ready", "preliminary", "stale_watch", "no_measurements")
}

func TestPresentationParityLegacyBlockNight(t *testing.T) {
	reached := compareParity(t, nightGrid(), legacyBlock)
	wantReached(t, reached, "night", "preliminary")
	for _, reason := range []string{"verdict.night.calm", "verdict.night.late"} {
		found := false
		for k := range reached {
			if strings.HasPrefix(k, "night/") && strings.HasSuffix(k, "/"+oracleText(reason)) {
				found = true
			}
		}
		if !found {
			t.Errorf("the night grid never showed %s", reason)
		}
	}
}

func oracleText(key string) string {
	text, _ := dbtmetrics.Presentation().InsightText(key, "en")
	return text
}

// The named boundaries of the owner's list, asserted on the visible output of
// the /3 path as well as against the oracle.
func TestPresentationBoundaries(t *testing.T) {
	base := parityCase{state: "ready", source: SourceExact, resMode: "moderate", resAction: "moderate_activity", decisionMode: "moderate",
		readiness: 65, wake: intp(420), need: f64(8), pastCap: true}
	for _, tc := range []struct {
		h, m int
		part string
	}{{11, 59, "morning"}, {12, 0, "day"}, {18, 59, "day"}, {19, 0, "evening"}} {
		c := base
		c.now = clock(tc.h, tc.m)
		res := c.result()
		p := LegacyPresentation(c.input(res))
		res.Version, res.Presentation = 3, &p
		if got := Render(c.input(res)).Verdict.DayPart; got != tc.part {
			t.Errorf("%02d:%02d day part %q, want %q", tc.h, tc.m, got, tc.part)
		}
	}
	// Preliminary cap: a hard day before the night arrives is a steady day.
	c := base
	c.state, c.resMode, c.resAction, c.now, c.pastCap = "waiting_sleep", "push_hard", "keep_intensity", clock(9, 0), false
	res := c.result()
	p := LegacyPresentation(c.input(res))
	res.Version, res.Presentation = 3, &p
	v := Render(c.input(res)).Verdict
	if v.State != "preliminary" || v.Mode != "moderate" || v.Action == nil || v.Action.ID != "moderate_activity" {
		t.Errorf("preliminary push_hard must be a moderate day: %+v", v)
	}
}

// ---------------------------------------------------------------- database

func parityConn(t *testing.T) (*pgx.Conn, context.Context) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, testdb.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn, ctx
}

// macroRow is one receipt of the macro's input relation.
type macroRow struct {
	InputHash string          `json:"input_hash"`
	Inputs    json.RawMessage `json:"inputs"`
	D         string          `json:"d"`
	Policy    json.RawMessage `json:"policy"`
	Mode      *string         `json:"mode"`
	ActionID  *string         `json:"action_id"`
	WakeN     *float64        `json:"wake_n"`
	NeedN     *float64        `json:"need_n"`
	Evening   *int            `json:"evening_bedtime"`
}

// runMacro runs insight_presentation_v1 on the rows and returns the block of
// each input hash.
func runMacro(t *testing.T, conn *pgx.Conn, ctx context.Context, rows []macroRow) map[string]Presentation {
	t.Helper()
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	sql := `select input_hash, presentation::text from (` + dbtmetrics.InsightPresentationSQL(
		`(select * from jsonb_to_recordset($1::jsonb) as t(input_hash text, inputs jsonb, d date, policy jsonb, mode text, action_id text,
			wake_n float8, need_n float8, evening_bedtime int))`) + `) x`
	res, err := conn.Query(ctx, sql, json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	out := map[string]Presentation{}
	for res.Next() {
		var hash, text string
		if err := res.Scan(&hash, &text); err != nil {
			t.Fatal(err)
		}
		var p Presentation
		if err := json.Unmarshal([]byte(text), &p); err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		out[hash] = p
	}
	if err := res.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func fixtureKey(c parityCase) string {
	ev := "-"
	if c.evening != nil {
		ev = fmt.Sprint(c.evening.BedtimeMin)
	}
	wake, need := "-", "-"
	if c.wake != nil {
		wake = fmt.Sprint(*c.wake)
	}
	if c.need != nil {
		need = fmt.Sprint(*c.need)
	}
	return strings.Join([]string{c.resMode, c.resAction, wake, need, ev}, "|")
}

// macroBlocks computes the macro block of every distinct fixture of the cases.
func macroBlocks(t *testing.T, cases []parityCase) func(parityCase, RenderInput) Presentation {
	t.Helper()
	conn, ctx := parityConn(t)
	policy, err := dbtmetrics.InsightPolicyJSON()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var rows []macroRow
	for _, c := range cases {
		key := fixtureKey(c)
		if seen[key] {
			continue
		}
		seen[key] = true
		row := macroRow{InputHash: key, Inputs: json.RawMessage(`{"date":"2026-12-07","readiness":65,"series":{"sleep_duration":[]}}`),
			D: "2026-12-07", Policy: policy, Mode: &c.resMode, ActionID: &c.resAction}
		if c.wake != nil {
			w := float64(*c.wake)
			row.WakeN = &w
		}
		row.NeedN = c.need
		if c.evening != nil {
			row.Evening = &c.evening.BedtimeMin
		}
		rows = append(rows, row)
	}
	blocks := runMacro(t, conn, ctx, rows)
	if len(blocks) != len(rows) {
		t.Fatalf("macro returned %d blocks for %d receipts", len(blocks), len(rows))
	}
	return func(c parityCase, in RenderInput) Presentation { return blocks[fixtureKey(c)] }
}

// TestInsightPresentationMacroMatchesRenderOracle runs the insight_presentation_v1
// macro and renders its blocks against the previous presenter: every visible
// decision (title, action, mode, findings shown and dropped, bedtime text,
// day part) must be the one the Go code took before /3.
func TestInsightPresentationMacroMatchesRenderOracle(t *testing.T) {
	cases := append(decisionGrid(), nightGrid()...)
	wantReached(t, compareParity(t, cases, macroBlocks(t, cases)), "ready", "preliminary", "stale_watch", "no_measurements", "night")
}

// The macro block equals the derivation of the Go fallback, field by field.
func TestInsightPresentationMacroMatchesLegacyDerivation(t *testing.T) {
	cases := append(decisionGrid(), nightGrid()...)
	block := macroBlocks(t, cases)
	checked := map[string]bool{}
	for _, c := range cases {
		key := fixtureKey(c)
		if checked[key] || c.noResult {
			continue
		}
		checked[key] = true
		in := c.input(c.result())
		got, want := block(c, in), LegacyPresentation(in)
		// the legacy wake is the receipt field; the macro knows only wake_n
		if !reflect.DeepEqual(got.Preliminary, want.Preliminary) || !reflect.DeepEqual(got.Night, want.Night) ||
			got.DayParts != want.DayParts || !reflect.DeepEqual(got.StandIn, want.StandIn) ||
			!reflect.DeepEqual(got.Update.Rules, want.Update.Rules) || got.Update.Fallback != want.Update.Fallback {
			t.Errorf("%s: macro %+v night %+v, Go %+v night %+v", key, got.Preliminary, got.Night, want.Preliminary, want.Night)
		}
	}
	if len(checked) < 20 {
		t.Fatalf("only %d fixtures checked", len(checked))
	}
}

func TestInsightPresentationBlockNamesTheOwnersBoundaries(t *testing.T) {
	conn, ctx := parityConn(t)
	policy, err := dbtmetrics.InsightPolicyJSON()
	if err != nil {
		t.Fatal(err)
	}
	mode, action := "push_hard", "keep_intensity"
	blocks := runMacro(t, conn, ctx, []macroRow{{InputHash: "h", Inputs: json.RawMessage(`{"date":"2026-12-07","readiness":70,"series":{"sleep_duration":[]}}`),
		D: "2026-12-07", Policy: policy, Mode: &mode, ActionID: &action}})
	p := blocks["h"]
	if p.DayParts != (DayParts{MorningUntilHour: 12, DayUntilHour: 19}) {
		t.Errorf("day parts %+v", p.DayParts)
	}
	if p.Preliminary.Mode == nil || *p.Preliminary.Mode != "moderate" || p.Preliminary.ActionID == nil || *p.Preliminary.ActionID != "moderate_activity" {
		t.Errorf("a hard day is capped to a steady one: %+v", p.Preliminary)
	}
	if !p.StandIn.SameModeOnly || !p.StandIn.DropOnReadinessMismatch || !slices.Equal(p.StandIn.DropKinds, []string{"trend_positive"}) ||
		!slices.Equal(p.StandIn.DropModes, []string{"rest", "active_recovery"}) {
		t.Errorf("stand-in rules %+v", p.StandIn)
	}
	if p.Night.BedtimeMin != nil || p.Night.PastFromMin != nil || p.Night.DefaultWakeMin != 420 {
		t.Errorf("no wake time and no need, no bedtime, the published default wake: %+v", p.Night)
	}
}

// ------------------------------------------------------------ update reason

type updateCase struct {
	name      string
	prev, cur *Inputs
	findings  []string
	delivered []string
}

func updateInputs(sleepToday *float64, readiness *int) *Inputs {
	in := &Inputs{Date: "2026-06-15", Readiness: readiness, Series: map[string][]Point{"sleep_duration": {{Date: "2026-06-14", Value: 7}}}}
	if sleepToday != nil {
		in.Series["sleep_duration"] = append(in.Series["sleep_duration"], Point{Date: "2026-06-15", Value: *sleepToday})
	}
	return in
}

func updateCases() []updateCase {
	ip := func(v int) *int { return &v }
	fp := func(v float64) *float64 { return &v }
	return []updateCase{
		{"illness appears", updateInputs(fp(7.5), ip(60)), updateInputs(fp(7.5), ip(60)), []string{"illness_like"}, []string{"hrv:down"}},
		{"illness already delivered", updateInputs(fp(7.5), ip(60)), updateInputs(fp(7.5), ip(60)), []string{"illness_like"}, []string{"illness_like"}},
		{"illness beats sleep and recovery", updateInputs(fp(7.5), ip(60)), updateInputs(fp(6), ip(80)), []string{"illness_like"}, nil},
		{"sleep corrected", updateInputs(fp(7.5), ip(60)), updateInputs(fp(7.25), ip(60)), nil, nil},
		{"sleep below receipt precision", updateInputs(fp(7.5), ip(60)), updateInputs(fp(7.5000004), ip(60)), nil, nil},
		{"sleep at the rounding edge", updateInputs(fp(7.4995), ip(60)), updateInputs(fp(7.4996), ip(60)), nil, nil},
		{"night arrived", updateInputs(nil, ip(60)), updateInputs(fp(7.25), ip(60)), nil, nil},
		{"night disappeared", updateInputs(fp(7.25), ip(60)), updateInputs(nil, ip(60)), nil, nil},
		{"no night on either side, recovery changed", updateInputs(nil, ip(60)), updateInputs(nil, ip(61)), nil, nil},
		{"sleep beats recovery", updateInputs(fp(7), ip(60)), updateInputs(fp(7.5), ip(61)), nil, nil},
		{"recovery changed", updateInputs(fp(7.5), ip(60)), updateInputs(fp(7.5), ip(61)), nil, nil},
		{"recovery missing before", updateInputs(fp(7.5), nil), updateInputs(fp(7.5), ip(61)), nil, nil},
		{"recovery missing now", updateInputs(fp(7.5), ip(60)), updateInputs(fp(7.5), nil), nil, nil},
		{"recovery missing both", updateInputs(fp(7.5), nil), updateInputs(fp(7.5), nil), nil, nil},
		{"nothing changed", updateInputs(fp(7.5), ip(60)), updateInputs(fp(7.5), ip(60)), []string{"hrv:down"}, []string{"hrv:down"}},
	}
}

func (c updateCase) result() *Result {
	res := &Result{Schema: "insight_day/2", Version: 2}
	for _, k := range c.findings {
		res.Findings = append(res.Findings, ResultFinding{FindingKey: k, Kind: "signal"})
	}
	return res
}

// factRow is a receipt of the macro for its update facts.
func (c updateCase) rows(t *testing.T, policy json.RawMessage) []macroRow {
	t.Helper()
	mk := func(hash string, in *Inputs) macroRow {
		raw, err := in.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		mode := "moderate"
		return macroRow{InputHash: hash, Inputs: raw, D: in.Date, Policy: policy, Mode: &mode}
	}
	return []macroRow{mk(c.name+"|prev", c.prev), mk(c.name+"|cur", c.cur)}
}

func TestUpdateReasonLegacyFactsMatchOracle(t *testing.T) {
	for _, c := range updateCases() {
		want := oracleDeriveUpdateReason(c.prev, c.cur, c.result(), c.delivered)
		if got := UpdateReason(c.result(), c.cur, UpdateFactsFromInputs(c.prev), c.delivered); got != want {
			t.Errorf("%s: %q, want %q", c.name, got, want)
		}
	}
}

// TestInsightUpdateFactsMacroMatchesUpdateReasonOracle takes the facts of both
// receipts from the dbt macro and the rules from its block and must name the
// reason the former Go function named.
func TestInsightUpdateFactsMacroMatchesUpdateReasonOracle(t *testing.T) {
	conn, ctx := parityConn(t)
	policy, err := dbtmetrics.InsightPolicyJSON()
	if err != nil {
		t.Fatal(err)
	}
	var rows []macroRow
	for _, c := range updateCases() {
		rows = append(rows, c.rows(t, policy)...)
	}
	blocks := runMacro(t, conn, ctx, rows)
	for _, c := range updateCases() {
		want := oracleDeriveUpdateReason(c.prev, c.cur, c.result(), c.delivered)
		cur, prev := blocks[c.name+"|cur"], blocks[c.name+"|prev"]
		res := c.result()
		res.Schema, res.Version, res.Presentation = "insight_day/3", 3, &cur
		// /3 delivered and /3 current: facts from dbt on both sides.
		if got := UpdateReason(res, c.cur, prev.Update.Facts, c.delivered); got != want {
			t.Errorf("%s: /3 over /3 %q, want %q", c.name, got, want)
		}
		// /3 current over a delivered revision of an earlier version.
		if got := UpdateReason(res, c.cur, UpdateFactsFromInputs(c.prev), c.delivered); got != want {
			t.Errorf("%s: /3 over /2 %q, want %q", c.name, got, want)
		}
	}
}

func TestDayPartBoundariesFollowThePolicy(t *testing.T) {
	for _, tc := range []struct {
		h, m int
		want string
	}{{0, 0, "morning"}, {11, 59, "morning"}, {12, 0, "day"}, {18, 59, "day"}, {19, 0, "evening"}, {23, 59, "evening"}} {
		if got := DayPart(clock(tc.h, tc.m)); got != tc.want {
			t.Errorf("%02d:%02d = %s, want %s", tc.h, tc.m, got, tc.want)
		}
		if got := oracleDayPart(clock(tc.h, tc.m)); got != tc.want {
			t.Errorf("oracle %02d:%02d = %s, want %s", tc.h, tc.m, got, tc.want)
		}
	}
}

// A receipt whose numbers cannot be represented must not abort the batch: the
// readiness and the sleep value that underflow float8 read as unknown, a sleep
// need or wake time too large for an integer minute gives no bedtime, and the
// receipts next to it still get their block.
func TestInsightPresentationMacroSurvivesUnrepresentableNumbers(t *testing.T) {
	conn, ctx := parityConn(t)
	policy, err := dbtmetrics.InsightPolicyJSON()
	if err != nil {
		t.Fatal(err)
	}
	mode, action := "moderate", "moderate_activity"
	f := func(v float64) *float64 { return &v }
	row := func(hash, inputs string, wake, need *float64, evening *int) macroRow {
		return macroRow{InputHash: hash, Inputs: json.RawMessage(inputs), D: "2026-12-07", Policy: policy, Mode: &mode, ActionID: &action,
			WakeN: wake, NeedN: need, Evening: evening}
	}
	const normal = `{"date":"2026-12-07","readiness":65,"series":{"sleep_duration":[["2026-12-07",7.5]]}}`
	evening := 1365
	blocks := runMacro(t, conn, ctx, []macroRow{
		row("ok", normal, f(420), f(8), nil),
		row("tiny-readiness", `{"date":"2026-12-07","readiness":1e-400,"series":{"sleep_duration":[]}}`, nil, nil, nil),
		row("tiny-sleep", `{"date":"2026-12-07","readiness":65,"series":{"sleep_duration":[["2026-12-07",1e-400]]}}`, nil, nil, nil),
		row("huge-need", normal, f(420), f(40000000), nil),
		row("need-beyond-range", normal, f(420), f(1e300), nil),
		row("huge-wake-with-evening", normal, f(1e14), f(8), &evening),
	})
	if len(blocks) != 6 {
		t.Fatalf("every receipt must get a block, got %d", len(blocks))
	}
	facts := func(h string) map[string]*float64 { return blocks[h].Update.Facts }
	if got := facts("ok"); got[FactReadiness] == nil || *got[FactReadiness] != 65 || got[FactSleepToday] == nil || *got[FactSleepToday] != 7500 {
		t.Errorf("normal facts %+v", got)
	}
	if got := facts("tiny-readiness"); got[FactReadiness] != nil {
		t.Errorf("an underflowing readiness reads as unknown: %v", *got[FactReadiness])
	}
	if got := facts("tiny-sleep"); got[FactSleepToday] != nil || got[FactReadiness] == nil {
		t.Errorf("an underflowing sleep value reads as unknown, readiness stays: %+v", got)
	}
	if n := blocks["ok"].Night; n.BedtimeMin == nil || *n.BedtimeMin != 420-480+1440 {
		t.Errorf("bedtime of 07:00 minus 8 h: %+v", n)
	}
	// 40 million hours of need is a bedtime like any other: 420 - 40e6*60 minutes, wrapped
	if n := blocks["huge-need"].Night; n.BedtimeMin == nil || *n.BedtimeMin != ((420-2400000000)%1440+1440)%1440 {
		t.Errorf("huge need keeps exact arithmetic: %+v", n)
	}
	if n := blocks["need-beyond-range"].Night; n.BedtimeMin != nil || n.PastFromMin != nil {
		t.Errorf("a need beyond the numeric range gives no bedtime: %+v", n)
	}
	if n := blocks["huge-wake-with-evening"].Night; n.BedtimeMin == nil || n.PastFromMin == nil || n.DefaultWakeMin != 420 {
		t.Errorf("an unusable wake time falls back to the default wake: %+v", n)
	}
}

func TestRoutineEveningRetainsSleepAndPrecautions(t *testing.T) {
	c := parityCase{state: "ready", source: SourceExact, resMode: "moderate", resAction: "moderate_activity", decisionMode: "moderate", now: clock(22, 56), evening: &ResultEvening{WakeMin: 569, BedtimeMin: 75, SleepNeedH: 8, Basis: "goal"}}
	result := c.result()
	result.Verdict.ReasonFindingID = ""
	result.Verdict.ReasonKey = "verdict.reason.all_usual"
	for _, lang := range []string{"ru", "en", "sr"} {
		in := c.input(result)
		in.Lang = lang
		v := Render(in)
		if v.Verdict.Action != nil || v.Evening == nil || v.Evening.Text == "" {
			t.Fatalf("routine evening %s: %+v", lang, v.Verdict)
		}
		in.Now = clock(13, 0)
		if Render(in).Verdict.Action == nil {
			t.Fatal("lost daytime action")
		}
		in.Now = c.now
		result.Verdict.ReasonFindingID = "stress"
		if Render(in).Verdict.Action == nil {
			t.Fatal("lost finding-specific action")
		}
		result.Verdict.ReasonFindingID = ""
	}
}
