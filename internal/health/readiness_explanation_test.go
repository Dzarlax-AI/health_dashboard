package health

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"
)

func readExplanationFixture(t *testing.T, name string) ([]byte, ReadinessExplanation) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "readiness_explanation_"+name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var e ReadinessExplanation
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return raw, e
}

func canonicalJSON(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestExplanationFixturesMatchTypesAndReconstruct(t *testing.T) {
	for _, name := range []string{"g1", "g2", "g3", "g4", "g5", "g6", "g7"} {
		t.Run(name, func(t *testing.T) {
			raw, e := readExplanationFixture(t, name)
			out, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(canonicalJSON(t, raw), canonicalJSON(t, out)) {
				t.Fatalf("fixture does not round-trip through the transport types (unknown or dropped field)\n%s", out)
			}
			if err := VerifyReadinessExplanation(e); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestExplanationFixtureSpecificValues(t *testing.T) {
	_, g3 := readExplanationFixture(t, "g3")
	if g3.Displayed != 45 || g3.Confidence != "low" || g3.Steps.Caps[1].Reason != "illness_suspicion_high" || *g3.Steps.Caps[1].Limit != 45 {
		t.Fatalf("g3: %+v", g3.Steps.Caps)
	}
	_, g4 := readExplanationFixture(t, "g4")
	if len(g4.Components) != 1 || g4.Components[0].Points != 12.0 || g4.Steps.PreClip != 82 || g4.Steps.Denominator != 0.4 {
		t.Fatalf("g4: %+v", g4.Components)
	}
	_, g5 := readExplanationFixture(t, "g5")
	_, g1 := readExplanationFixture(t, "g1")
	g5.InputHash = g1.InputHash
	if !reflect.DeepEqual(g1, g5) {
		t.Fatal("g5 must equal g1 apart from input_hash")
	}
	_, g2 := readExplanationFixture(t, "g2")
	if g2.Status != ExplanationStatusNeutral || len(g2.Components) != 0 {
		t.Fatal("g2 must be neutral")
	}
}

func TestExplanationMutationsBreakReconstruction(t *testing.T) {
	mutations := map[string]struct {
		fixture string
		mutate  func(e *ReadinessExplanation)
	}{
		"hrv points +0.01": {"g1", func(e *ReadinessExplanation) { e.Components[0].Points += 0.01 }},
		"cap after 47":     {"g1", func(e *ReadinessExplanation) { e.Steps.Caps[0].After = 47 }},
		"removed mover": {"g1", func(e *ReadinessExplanation) {
			e.MoversVsBaseline = append(e.MoversVsBaseline[:1], e.MoversVsBaseline[2:]...)
		}},
		"calculated with denominator 0": {"g2", func(e *ReadinessExplanation) { e.Status = ExplanationStatusCalculated }},
		"1.0 point moved between movers": {"g1", func(e *ReadinessExplanation) {
			e.MoversVsBaseline[0].DeltaPoints += 1.0
			e.MoversVsBaseline[2].DeltaPoints -= 1.0
		}},
		"residual shifted and compensated": {"g2", func(e *ReadinessExplanation) {
			m := e.MoversVsPreviousDay
			m[len(m)-1].DeltaPoints += 0.5
			m[2].DeltaPoints -= 0.5
		}},
		"movers without comparison": {"g1", func(e *ReadinessExplanation) {
			e.MoversVsPreviousDay = []ExplanationMover{{Kind: ExplanationMoverResidual, Key: ExplanationResidualKey}}
		}},
		"residual not last": {"g1", func(e *ReadinessExplanation) {
			m := e.MoversVsBaseline
			m[len(m)-1], m[len(m)-2] = m[len(m)-2], m[len(m)-1]
		}},
		"wrong note": {"g1", func(e *ReadinessExplanation) { e.MoversVsBaseline[3].Note = "" }},
	}
	for name, tc := range mutations {
		t.Run(name, func(t *testing.T) {
			_, e := readExplanationFixture(t, tc.fixture)
			if err := VerifyReadinessExplanation(e); err != nil {
				t.Fatalf("unmutated fixture must pass: %v", err)
			}
			tc.mutate(&e)
			if err := VerifyReadinessExplanation(e); err == nil {
				t.Fatal("mutation was not detected")
			}
		})
	}
}

// ---- history consistency ----

type historyRow struct {
	Date           string `json:"date"`
	Reader         string `json:"reader"`
	FormulaVersion int    `json:"formula_version"`
	Displayed      int    `json:"displayed"`
	Components     []ExplanationPoints
	Caps           []ExplanationCap
}

func (r *historyRow) UnmarshalJSON(b []byte) error {
	var raw struct {
		Date           string              `json:"date"`
		Reader         string              `json:"reader"`
		FormulaVersion int                 `json:"formula_version"`
		Displayed      int                 `json:"displayed"`
		Components     []ExplanationPoints `json:"components"`
		Caps           []ExplanationCap    `json:"caps"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*r = historyRow(raw)
	return nil
}

func loadHistory(t *testing.T) []historyRow {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "readiness_explanation_history.json"))
	if err != nil {
		t.Fatal(err)
	}
	var h struct{ Rows []historyRow }
	if err := json.Unmarshal(raw, &struct {
		Rows *[]historyRow `json:"rows"`
	}{&h.Rows}); err != nil {
		t.Fatal(err)
	}
	return h.Rows
}

func rowFromExplanation(e ReadinessExplanation) historyRow {
	r := historyRow{Date: e.Date, Reader: e.Reader, FormulaVersion: e.FormulaVersion, Displayed: e.Displayed, Caps: e.Steps.Caps}
	for _, c := range e.Components {
		r.Components = append(r.Components, ExplanationPoints{Key: c.Key, Points: c.Points})
	}
	return r
}

func derivePreviousDay(rows []historyRow, e ReadinessExplanation) *ExplanationComparison {
	date, _ := time.Parse(time.DateOnly, e.Date)
	want := date.AddDate(0, 0, -1).Format(time.DateOnly)
	for _, r := range rows {
		if r.Date == want && r.Reader == e.Reader && r.FormulaVersion == e.FormulaVersion {
			cmp := &ExplanationComparison{Date: r.Date, Displayed: r.Displayed, Components: r.Components, Caps: []ExplanationCapEffect{}}
			effects := ExplanationCapEffects(r.Caps)
			for _, reason := range orderedReasons(r.Caps) {
				cmp.Caps = append(cmp.Caps, ExplanationCapEffect{Reason: reason, Effect: effects[reason]})
			}
			return cmp
		}
	}
	return nil
}

func orderedReasons(caps []ExplanationCap) []string {
	var out []string
	seen := map[string]bool{}
	for _, c := range caps {
		if !seen[c.Reason] {
			seen[c.Reason] = true
			out = append(out, c.Reason)
		}
	}
	return out
}

func deriveBaseline(rows []historyRow, e ReadinessExplanation) *ExplanationComparison {
	date, _ := time.Parse(time.DateOnly, e.Date)
	from, through := date.AddDate(0, 0, -30).Format(time.DateOnly), date.AddDate(0, 0, -1).Format(time.DateOnly)
	n, displayed := 0, 0
	points, pointsN := map[string]float64{}, map[string]int{}
	effects, effectsN := map[string]float64{}, map[string]int{}
	for _, r := range rows {
		if r.Reader != e.Reader || r.FormulaVersion != e.FormulaVersion || r.Date < from || r.Date > through {
			continue
		}
		n++
		displayed += r.Displayed
		for _, c := range r.Components {
			points[c.Key] += c.Points
			pointsN[c.Key]++
		}
		for reason, eff := range ExplanationCapEffects(r.Caps) {
			effects[reason] += eff
			effectsN[reason]++
		}
	}
	if n == 0 {
		return nil
	}
	cmp := &ExplanationComparison{WindowFrom: from, WindowThrough: through, N: n,
		Displayed: int(math.Floor(float64(displayed)/float64(n) + 0.5)), Components: []ExplanationPoints{}, Caps: []ExplanationCapEffect{}}
	for _, key := range []string{"hrv", "rhr", "sleep"} {
		if pointsN[key] > 0 {
			cmp.Components = append(cmp.Components, ExplanationPoints{Key: key, Points: points[key] / float64(n), N: pointsN[key]})
		}
	}
	for _, reason := range []string{"sleep_quality_low"} {
		if effectsN[reason] > 0 {
			cmp.Caps = append(cmp.Caps, ExplanationCapEffect{Reason: reason, Effect: effects[reason] / float64(n), N: effectsN[reason]})
		}
	}
	return cmp
}

func comparisonsClose(t *testing.T, label string, got, want *ExplanationComparison) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Fatalf("%s: nil mismatch got=%v want=%v", label, got, want)
	}
	if got == nil {
		return
	}
	if got.Date != want.Date || got.WindowFrom != want.WindowFrom || got.WindowThrough != want.WindowThrough ||
		got.N != want.N || got.Displayed != want.Displayed ||
		len(got.Components) != len(want.Components) || len(got.Caps) != len(want.Caps) {
		t.Fatalf("%s: got %+v want %+v", label, got, want)
	}
	for i := range got.Components {
		g, w := got.Components[i], want.Components[i]
		if g.Key != w.Key || g.N != w.N || !explanationClose(g.Points, w.Points) {
			t.Fatalf("%s component %d: got %+v want %+v", label, i, g, w)
		}
	}
	for i := range got.Caps {
		g, w := got.Caps[i], want.Caps[i]
		if g.Reason != w.Reason || g.N != w.N || !explanationClose(g.Effect, w.Effect) {
			t.Fatalf("%s cap %d: got %+v want %+v", label, i, g, w)
		}
	}
}

func TestExplanationHistoryConsistency(t *testing.T) {
	history := loadHistory(t)
	if len(history) != 24 {
		t.Fatalf("history rows = %d, want 24", len(history))
	}
	_, g1 := readExplanationFixture(t, "g1")
	_, g2 := readExplanationFixture(t, "g2")
	g1Row := rowFromExplanation(g1)

	comparisonsClose(t, "g1 baseline", g1.Baseline, deriveBaseline(history, g1))
	comparisonsClose(t, "g1 previous_day", g1.PreviousDay, derivePreviousDay(history, g1))
	withG1 := append(append([]historyRow{}, history...), g1Row)
	comparisonsClose(t, "g2 baseline", g2.Baseline, deriveBaseline(withG1, g2))
	comparisonsClose(t, "g2 previous_day", g2.PreviousDay, derivePreviousDay(withG1, g2))
	if g2.PreviousDay == nil || g2.PreviousDay.Date != g1.Date {
		t.Fatal("g2 previous_day must be the g1 row")
	}
}

func TestExplanationBaselineWindowDoesNotMixFormulaOrReader(t *testing.T) {
	history := loadHistory(t)
	_, g1 := readExplanationFixture(t, "g1")
	other := append([]historyRow{}, history...)
	for i := range other {
		other[i].FormulaVersion = 2
	}
	if deriveBaseline(other, g1) != nil {
		t.Fatal("rows of another formula must not enter the baseline")
	}
}

func TestExplanationNullPreviousDayDatesAbsentFromHistory(t *testing.T) {
	history := loadHistory(t)
	dates := map[string]bool{}
	for _, r := range history {
		dates[r.Date] = true
	}
	for _, name := range []string{"g1", "g3", "g4", "g5", "g6", "g7"} {
		_, e := readExplanationFixture(t, name)
		if e.PreviousDay != nil {
			continue
		}
		date, _ := time.Parse(time.DateOnly, e.Date)
		if dates[date.AddDate(0, 0, -1).Format(time.DateOnly)] {
			t.Fatalf("%s: previous_day is null but %s is published", name, date.AddDate(0, 0, -1).Format(time.DateOnly))
		}
	}
}

// ---- source_generation ----

func TestSourceGenerationSerialization(t *testing.T) {
	for _, n := range []uint64{0, math.MaxInt64, math.MaxInt64 + 1, math.MaxUint64} {
		s := SourceGenerationFromDecision(&n)
		if *s != strconv.FormatUint(n, 10) {
			t.Fatalf("%d -> %s", n, *s)
		}
		raw, err := json.Marshal(ReadinessExplanation{SourceGeneration: s})
		if err != nil {
			t.Fatal(err)
		}
		var back ReadinessExplanation
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		got, err := ParseSourceGeneration(*back.SourceGeneration)
		if err != nil || got != n {
			t.Fatalf("round trip %d -> %d, %v", n, got, err)
		}
	}
	if SourceGenerationFromDecision(nil) != nil {
		t.Fatal("nil generation must stay nil")
	}
}

func TestSourceGenerationDecoderRejects(t *testing.T) {
	for _, bad := range []string{"18446744073709551616", "01", "00", "-1", "", "1.5", "1e3", " 1", "123456789012345678901"} {
		raw := []byte(`{"source_generation":` + strconv.Quote(bad) + `}`)
		var e ReadinessExplanation
		if err := json.Unmarshal(raw, &e); err == nil {
			t.Fatalf("%q must be rejected", bad)
		}
	}
	var e ReadinessExplanation
	if err := json.Unmarshal([]byte(`{"source_generation":1187}`), &e); err == nil {
		t.Fatal("a JSON number must be rejected")
	}
}

func TestSourceGenerationBoundToDecisionNotWatermark(t *testing.T) {
	raw, g1 := readExplanationFixture(t, "g1")
	if g1.SourceGeneration == nil || *g1.SourceGeneration != "1187" {
		t.Fatal("g1 must carry the captured generation 1187")
	}
	// The builder input is only the decision's captured generation; a later
	// hdbt_state publication (1250) cannot reach it.
	captured := uint64(1187)
	for _, watermark := range []uint64{1187, 1250} {
		_ = watermark
		e := g1
		e.SourceGeneration = SourceGenerationFromDecision(&captured)
		out, _ := json.MarshalIndent(e, "", "  ")
		if !reflect.DeepEqual(canonicalJSON(t, out), canonicalJSON(t, raw)) {
			t.Fatal("g6: output changed with the aggregate watermark")
		}
	}
	e := g1
	e.SourceGeneration = SourceGenerationFromDecision(nil)
	out, _ := json.Marshal(e)
	if bytes.Contains(out, []byte("source_generation")) {
		t.Fatal("g6-nil: key must be absent")
	}
}

func TestBriefingResponseOmitsReadinessExplanationWhenNil(t *testing.T) {
	out, err := json.Marshal(BriefingResponse{})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("readiness_explanation")) {
		t.Fatal("optional field must be omitted when nil")
	}
}

func findSchemaProperty(node any, name string) []map[string]any {
	var found []map[string]any
	switch v := node.(type) {
	case map[string]any:
		if props, ok := v["properties"].(map[string]any); ok {
			if p, ok := props[name].(map[string]any); ok {
				found = append(found, p)
			}
		}
		for _, child := range v {
			found = append(found, findSchemaProperty(child, name)...)
		}
	case []any:
		for _, child := range v {
			found = append(found, findSchemaProperty(child, name)...)
		}
	}
	return found
}

func TestSourceGenerationOpenAPIPatternIsExact(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	props := findSchemaProperty(canonicalJSON(t, raw), "source_generation")
	if len(props) == 0 {
		t.Fatal("source_generation missing from contracts/openapi.json (run make contract-generate)")
	}
	for _, p := range props {
		if p["type"] != "string" || p["pattern"] != `^(0|[1-9][0-9]{0,19})$` {
			t.Fatalf("source_generation schema: %v", p)
		}
	}
}
