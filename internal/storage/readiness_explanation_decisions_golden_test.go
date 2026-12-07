package storage

import (
	"encoding/json"
	"os"
	"testing"

	"health-receiver/internal/health"
)

// Golden fixtures of the two decisions readiness_explanation_v1 leaves to its
// sibling macros: which movers the explanation shows (readiness_top_movers_v1:
// the three largest by |delta|, ties in list order, and a residual of at least
// 0.5 points) and the state of each baseline (readiness_baseline_state_v1).
// The expected values were generated once from the Go selection that
// internal/explain and explanationBaselines used before the macros, after a
// parity run of both on every case. Inputs keep full precision (the edges are
// 0.5 +- 1e-12 and 1e-9 +- 1e-15); outputs compare within 1e-9, integers and
// enums exactly.
type decisionFixtures struct {
	Movers []struct {
		Name             string                    `json:"name"`
		Previous         []health.ExplanationMover `json:"previous"`
		Baseline         []health.ExplanationMover `json:"baseline"`
		ExpectedPrevious []health.ExplanationMover `json:"expected_previous"`
		ExpectedBaseline []health.ExplanationMover `json:"expected_baseline"`
	} `json:"movers"`
	Baselines []struct {
		Name          string   `json:"name"`
		Total         int      `json:"total"`
		Spread        *float64 `json:"spread"`
		ExpectedState string   `json:"expected_state"`
		ExpectedN     int      `json:"expected_n"`
	} `json:"baselines"`
}

func nonNilMovers(m []health.ExplanationMover) []health.ExplanationMover {
	if m == nil {
		return []health.ExplanationMover{}
	}
	return m
}

func TestReadinessExplanationDecisionMacrosMatchGoldenFixtures(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	raw, err := os.ReadFile("../../experiments/dbt_metrics/fixtures/readiness_explanation_decisions.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx decisionFixtures
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	if len(fx.Movers) < 15 || len(fx.Baselines) < 14 {
		t.Fatalf("fixture lost cases: %d movers, %d baselines", len(fx.Movers), len(fx.Baselines))
	}
	for _, c := range fx.Movers {
		t.Run("movers "+c.Name, func(t *testing.T) {
			prev, base, err := db.readReadinessTopMovers(ctx, c.Previous, c.Baseline)
			if err != nil {
				t.Fatal(err)
			}
			explanationApproxEqual(t, "previous", explanationJSON(t, nonNilMovers(c.ExpectedPrevious)), explanationJSON(t, nonNilMovers(prev)))
			explanationApproxEqual(t, "baseline", explanationJSON(t, nonNilMovers(c.ExpectedBaseline)), explanationJSON(t, nonNilMovers(base)))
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
