package storage

import (
	"encoding/json"
	"flag"
	"math"
	"os"
	"sort"
	"testing"

	"health-receiver/internal/health"
)

var updateDecisionFixtures = flag.Bool("update-decision-fixtures", false, "rewrite the golden fixtures of the readiness explanation decisions from the Go oracle")

// ---- Go oracles: the decisions internal/explain and explanationBaselines made
// before readiness_top_movers_v1 and readiness_baseline_state_v1.

func oracleSelectMovers(movers []health.ExplanationMover) []health.ExplanationMover {
	var top []health.ExplanationMover
	var residual *health.ExplanationMover
	for i := range movers {
		m := movers[i]
		if m.Kind == health.ExplanationMoverResidual {
			if math.Abs(m.DeltaPoints) >= 0.5 {
				residual = &m
			}
			continue
		}
		top = append(top, m)
	}
	sort.SliceStable(top, func(i, j int) bool { return math.Abs(top[i].DeltaPoints) > math.Abs(top[j].DeltaPoints) })
	if len(top) > 3 {
		top = top[:3]
	}
	if residual != nil {
		top = append(top, *residual)
	}
	return top
}

func oracleBaselineState(total int, spread *float64) (string, int) {
	if total < 9 {
		return "insufficient_observations", total
	}
	if spread != nil && *spread < 1e-9 {
		return "zero_spread", total - 7
	}
	return "valid", total - 7
}

// ---- cases

type moversFixture struct {
	Name     string                    `json:"name"`
	Previous []health.ExplanationMover `json:"previous"`
	Baseline []health.ExplanationMover `json:"baseline"`
	// Expected is what the macro must return for each list.
	ExpectedPrevious []health.ExplanationMover `json:"expected_previous"`
	ExpectedBaseline []health.ExplanationMover `json:"expected_baseline"`
}

type baselineFixture struct {
	Name          string   `json:"name"`
	Total         int      `json:"total"`
	Spread        *float64 `json:"spread"`
	ExpectedState string   `json:"expected_state"`
	ExpectedN     int      `json:"expected_n"`
}

type decisionFixtures struct {
	Movers    []moversFixture   `json:"movers"`
	Baselines []baselineFixture `json:"baselines"`
}

const decisionFixturePath = "../../experiments/dbt_metrics/fixtures/readiness_explanation_decisions.json"

func comp(key string, d float64, note string) health.ExplanationMover {
	return health.ExplanationMover{Kind: health.ExplanationMoverComponent, Key: key, DeltaPoints: d, Note: note}
}
func capm(key string, d float64) health.ExplanationMover {
	return health.ExplanationMover{Kind: health.ExplanationMoverCap, Key: key, DeltaPoints: d}
}
func resid(d float64) health.ExplanationMover {
	return health.ExplanationMover{Kind: health.ExplanationMoverResidual, Key: health.ExplanationResidualKey, DeltaPoints: d}
}

func decisionMoverCases() []moversFixture {
	f := func(name string, previous, baseline []health.ExplanationMover) moversFixture {
		return moversFixture{Name: name, Previous: previous, Baseline: baseline}
	}
	const eps = 1e-12
	return []moversFixture{
		f("empty lists", nil, nil),
		f("residual only below the threshold", []health.ExplanationMover{resid(0.3)}, []health.ExplanationMover{resid(-0.3)}),
		f("residual at the threshold", []health.ExplanationMover{resid(0.5)}, []health.ExplanationMover{resid(-0.5)}),
		f("residual just below the threshold", []health.ExplanationMover{resid(0.5 - eps)}, []health.ExplanationMover{resid(-(0.5 - eps))}),
		f("residual just above the threshold", []health.ExplanationMover{resid(0.5 + eps)}, []health.ExplanationMover{resid(-(0.5 + eps))}),
		f("residual of zero", []health.ExplanationMover{comp("hrv", 2, ""), resid(0)}, nil),
		f("fewer than three candidates",
			[]health.ExplanationMover{comp("sleep", -4, ""), comp("hrv", 1.5, ""), resid(0.2)},
			[]health.ExplanationMover{comp("rhr", 0.1, "absent_today"), resid(1.1)}),
		f("exactly three candidates",
			[]health.ExplanationMover{comp("sleep", -4, ""), capm("sleep_quality_low", -3), comp("hrv", 1.5, ""), resid(-0.7)}, nil),
		f("more than three candidates",
			[]health.ExplanationMover{comp("sleep", -18.6, ""), capm("sleep_quality_low", -9.5), comp("hrv", 5.2, ""), comp("rhr", -0.5, "absent_today"), resid(-0.6)},
			[]health.ExplanationMover{comp("sleep", 6, ""), comp("hrv", -5, "absent_before"), capm("illness_suspicion_high", -4), comp("rhr", 3, ""), resid(0.4)}),
		f("tie at rank three keeps list order",
			[]health.ExplanationMover{comp("sleep", 5, ""), comp("hrv", -4, ""), comp("rhr", 2, ""), capm("evidence", -2), resid(1)},
			[]health.ExplanationMover{comp("sleep", 5, ""), comp("hrv", 2, ""), comp("rhr", -2, ""), capm("evidence", 2)}),
		f("tie of equal magnitude and opposite sign at rank three",
			[]health.ExplanationMover{comp("hrv", 3, ""), capm("sleep_quality_low", -1.5), comp("sleep", 1.5, "")}, nil),
		f("tie of all candidates",
			[]health.ExplanationMover{comp("hrv", 1, ""), comp("rhr", 1, ""), comp("sleep", 1, ""), capm("a", 1), capm("b", 1)}, nil),
		f("unordered input is ordered by magnitude",
			[]health.ExplanationMover{comp("hrv", 0.5, ""), comp("rhr", -7, ""), comp("sleep", 2, ""), capm("evidence", -3)}, nil),
		f("residual not last in the list", []health.ExplanationMover{resid(2), comp("hrv", 1, "")}, nil),
		f("zero deltas", []health.ExplanationMover{comp("hrv", 0, ""), comp("rhr", 0, ""), resid(0)}, nil),
		f("residual larger than every component", []health.ExplanationMover{comp("hrv", 0.1, ""), resid(-9)}, []health.ExplanationMover{comp("hrv", 0.1, "absent_before")}),
	}
}

func decisionBaselineCases() []baselineFixture {
	f := func(v float64) *float64 { return &v }
	cases := []baselineFixture{}
	add := func(name string, total int, spread *float64) {
		cases = append(cases, baselineFixture{Name: name, Total: total, Spread: spread})
	}
	add("no observations", 0, nil)
	add("eight observations with a spread", 8, f(2))
	add("eight observations with a zero spread", 8, f(0))
	add("nine observations", 9, f(2))
	add("nine observations without a spread", 9, nil)
	add("ten observations", 10, f(0.5))
	add("thirty observations", 30, f(4))
	add("spread of zero", 20, f(0))
	add("spread just below 1e-9", 20, f(1e-9-1e-15))
	add("spread exactly 1e-9", 20, f(1e-9))
	add("spread just above 1e-9", 20, f(1e-9+1e-15))
	add("tiny spread", 20, f(1e-10))
	add("negative spread", 20, f(-1))
	add("zero spread without enough observations", 5, f(0))
	return cases
}

func fillOracleDecisions(fx *decisionFixtures) {
	for i := range fx.Movers {
		fx.Movers[i].ExpectedPrevious = nonNilMovers(oracleSelectMovers(fx.Movers[i].Previous))
		fx.Movers[i].ExpectedBaseline = nonNilMovers(oracleSelectMovers(fx.Movers[i].Baseline))
	}
	for i := range fx.Baselines {
		fx.Baselines[i].ExpectedState, fx.Baselines[i].ExpectedN = oracleBaselineState(fx.Baselines[i].Total, fx.Baselines[i].Spread)
	}
}

func nonNilMovers(m []health.ExplanationMover) []health.ExplanationMover {
	if m == nil {
		return []health.ExplanationMover{}
	}
	return m
}

func roundMovers(m []health.ExplanationMover) []health.ExplanationMover {
	for i := range m {
		m[i].DeltaPoints = math.Round(m[i].DeltaPoints*1e9) / 1e9
	}
	return m
}

// The Go oracle writes the golden fixtures once (go test -run
// TestWriteReadinessExplanationDecisionFixtures -update-decision-fixtures).
func TestWriteReadinessExplanationDecisionFixtures(t *testing.T) {
	if !*updateDecisionFixtures {
		t.Skip("run with -update-decision-fixtures to rewrite the fixtures")
	}
	fx := decisionFixtures{Movers: decisionMoverCases(), Baselines: decisionBaselineCases()}
	fillOracleDecisions(&fx)
	raw, err := json.MarshalIndent(fx, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(decisionFixturePath, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Parity of the macros with the Go oracle on every case.
func TestReadinessExplanationDecisionMacrosMatchGoOracle(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	fx := decisionFixtures{Movers: decisionMoverCases(), Baselines: decisionBaselineCases()}
	fillOracleDecisions(&fx)
	for _, c := range fx.Movers {
		t.Run("movers "+c.Name, func(t *testing.T) {
			prev, base, err := db.readReadinessTopMovers(ctx, c.Previous, c.Baseline)
			if err != nil {
				t.Fatal(err)
			}
			explanationApproxEqual(t, "previous", explanationJSON(t, c.ExpectedPrevious), explanationJSON(t, nonNilMovers(prev)))
			explanationApproxEqual(t, "baseline", explanationJSON(t, c.ExpectedBaseline), explanationJSON(t, nonNilMovers(base)))
		})
	}
	for _, c := range fx.Baselines {
		t.Run("baseline "+c.Name, func(t *testing.T) {
			states, err := db.readReadinessBaselineStates(ctx, [3]int{c.Total, c.Total, c.Total}, [3]*float64{c.Spread, c.Spread, c.Spread})
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range states {
				if s.State != c.ExpectedState || s.N != c.ExpectedN {
					t.Fatalf("%s: %+v, want %s n=%d", s.Key, s, c.ExpectedState, c.ExpectedN)
				}
			}
		})
	}
}
