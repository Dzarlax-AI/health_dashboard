package storage

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
)

func explanationApproxEqual(t *testing.T, path string, want, got any) {
	t.Helper()
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok || len(g) != len(w) {
			t.Fatalf("%s: shape %v != %v", path, want, got)
		}
		for k, v := range w {
			explanationApproxEqual(t, path+"."+k, v, g[k])
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			t.Fatalf("%s: length %v != %v", path, want, got)
		}
		for i := range w {
			explanationApproxEqual(t, fmt.Sprintf("%s[%d]", path, i), w[i], g[i])
		}
	case float64:
		g, ok := got.(float64)
		if !ok || math.Abs(g-w) > 1e-9 {
			t.Fatalf("%s: %v != %v", path, want, got)
		}
	default:
		if want != got {
			t.Fatalf("%s: %v != %v", path, want, got)
		}
	}
}

func explanationJSON(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// readiness_explanation_v1 reproduces the Go arithmetic it replaced (the oracle
// in readiness_explanation_oracle_test.go): integers, enums, orders and notes
// equal, floats within 1e-9.
func TestReadinessExplanationMacroMatchesGoOracle(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	const date = "2026-03-31"
	histDates := func(skip map[string]bool, extra ...string) []string {
		var out []string
		for n := 40; n >= 1; n-- { // 40..31 lie outside the 30-day window
			d := subtractDays(date, n)
			if !skip[d] {
				out = append(out, d)
			}
		}
		return append(out, extra...)
	}
	type tc struct {
		name              string
		today             func(*readinessScoreInput)
		history           func(i int, in *readinessScoreInput)
		skip              map[string]bool
		headline, illness string
		check             func(*testing.T, *readinessExplanationCalc)
	}
	cases := []tc{
		{name: "plain"},
		{name: "empty history", skip: func() map[string]bool {
			m := map[string]bool{}
			for n := 1; n <= 40; n++ {
				m[subtractDays(date, n)] = true
			}
			return m
		}(), check: func(t *testing.T, c *readinessExplanationCalc) {
			if c.PreviousDay != nil || c.Baseline != nil || len(c.MoversVsBaseline) != 0 {
				t.Fatalf("no history must give no comparison: %+v", c)
			}
		}},
		{name: "zero available weight", today: func(in *readinessScoreInput) {
			in.HRVPresent, in.RHRPresent, in.SleepPresent = false, false, false
		}, check: func(t *testing.T, c *readinessExplanationCalc) {
			if len(c.Components) != 0 || c.PreClip != 0 || c.Baseline == nil {
				t.Fatalf("neutral calc %+v", c)
			}
		}},
		{name: "missing yesterday with valid baseline", skip: map[string]bool{subtractDays(date, 1): true},
			check: func(t *testing.T, c *readinessExplanationCalc) {
				if c.PreviousDay != nil || len(c.MoversVsPreviousDay) != 0 || c.Baseline == nil || c.Baseline.N != 29 {
					t.Fatalf("previous %+v baseline %+v", c.PreviousDay, c.Baseline)
				}
			}},
		{name: "component disappearing renormalizes weights", history: func(i int, in *readinessScoreInput) {
			if i%3 == 0 { // rhr below 9 observations: absent in the history decision
				in.RHR = in.RHR[:8]
			}
			if i == 29 { // yesterday has no sleep component
				in.Sleep = in.Sleep[:5]
			}
		}, check: func(t *testing.T, c *readinessExplanationCalc) {
			var absent bool
			for _, m := range c.MoversVsPreviousDay {
				absent = absent || m.Note == "absent_before"
			}
			if !absent {
				t.Fatalf("expected an absent_before mover: %+v", c.MoversVsPreviousDay)
			}
		}},
		{name: "component absent today", today: func(in *readinessScoreInput) { in.RHRPresent = false },
			check: func(t *testing.T, c *readinessExplanationCalc) {
				var absent bool
				for _, m := range c.MoversVsPreviousDay {
					absent = absent || m.Note == "absent_today"
				}
				if !absent {
					t.Fatalf("expected an absent_today mover: %+v", c.MoversVsPreviousDay)
				}
			}},
		{name: "cap change without component change", today: func(in *readinessScoreInput) {
			in.HRV[0] = 80
			// Formula 4 derives the headline cap from the receipt's headline inputs.
			for n := 0; n < 30; n++ {
				v := 7 + float64(n%3)*0.25
				if n == 0 {
					v = 6.0
				}
				in.HeadlineSleep = append(in.HeadlineSleep, &v)
			}
		}, illness: "high", check: func(t *testing.T, c *readinessExplanationCalc) {
			var cap bool
			for _, m := range c.MoversVsBaseline {
				cap = cap || m.Kind == "cap"
			}
			if !cap || len(c.Caps) == 0 {
				t.Fatalf("expected a cap mover: %+v %+v", c.Caps, c.MoversVsBaseline)
			}
		}},
		{name: "evidence quality and ceiling caps", today: func(in *readinessScoreInput) {
			in.LowQuality, in.Provisional = true, true
			in.HRV[0] = 80
		}, illness: "moderate"},
		{name: "flat baseline", history: func(i int, in *readinessScoreInput) {
			for n := range in.Sleep {
				in.Sleep[n], in.HRV[n] = 7, 50
			}
		}, today: func(in *readinessScoreInput) {
			for n := range in.Sleep {
				in.Sleep[n], in.HRV[n] = 7, 50
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var histInputs []readinessScoreInput
			for i, d := range histDates(c.skip) {
				histInputs = append(histInputs, explanationInput(d, func(in *readinessScoreInput) {
					for n := range in.HRV {
						in.HRV[n] += float64((i + n) % 3)
					}
					if c.history != nil {
						c.history(i-10, in) // i-10: index of the in-window days, 29 = yesterday
					}
				}))
			}
			history, err := db.readReadinessMacroRows(ctx, "history", histInputs, "", "")
			if err != nil {
				t.Fatal(err)
			}
			today, err := db.readReadinessMacroRows(ctx, "morning", []readinessScoreInput{explanationInput(date, c.today)}, c.headline, c.illness)
			if err != nil {
				t.Fatal(err)
			}
			got, err := db.readReadinessExplanationCalc(ctx, today[0], history)
			if err != nil {
				t.Fatal(err)
			}
			want := oracleExplanationCalc(today[0], history)
			explanationApproxEqual(t, "calc", explanationJSON(t, want), explanationJSON(t, got))
			if c.check != nil {
				c.check(t, got)
			}
		})
	}
}
