package storage

import (
	"fmt"
	"testing"
	"time"

	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

// The readiness macros against results pinned from the former Go formulas
// (ComputeReadinessScore, computeReadinessWithEvidence). The fixture
// experiments/dbt_metrics/fixtures/golden/readiness_cases.json was generated
// once before those formulas were deleted and holds every input and result.
type readinessGoldenFile struct {
	Score []struct {
		Name            string
		HRV, RHR, Sleep []float64
		Want            int
	} `json:"score"`
	Evidence []struct {
		Name string
		Raw  health.RawMetrics
		Want struct {
			RawScore     int    `json:"raw_score"`
			DisplayScore int    `json:"display_score"`
			Confidence   string `json:"confidence"`
			CapReason    string `json:"cap_reason"`
			Serving      string `json:"serving"`
		}
	} `json:"evidence"`
}

func TestReadinessScoreMacroMatchesGolden(t *testing.T) {
	db, done := testDB(t)
	defer done()
	var golden readinessGoldenFile
	goldenfix.Read(t, "readiness_cases.json", &golden)
	if len(golden.Score) == 0 {
		t.Fatal("empty fixture")
	}
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	inputs := make([]readinessScoreInput, len(golden.Score))
	for i, c := range golden.Score {
		inputs[i] = readinessScoreInput{Date: start.AddDate(0, 0, i).Format(time.DateOnly), HRV: c.HRV, RHR: c.RHR, Sleep: c.Sleep}
	}
	got, err := db.readReadinessScores(t.Context(), "history", inputs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(golden.Score) {
		t.Fatalf("%d scores for %d cases", len(got), len(golden.Score))
	}
	byName := map[string]int{}
	for i, c := range golden.Score {
		if got[i].DisplayScore != c.Want {
			t.Errorf("%s: macro score %d, golden %d", c.Name, got[i].DisplayScore, c.Want)
		}
		if got[i].DisplayScore < 0 || got[i].DisplayScore > 100 {
			t.Errorf("%s: score %d out of bounds", c.Name, got[i].DisplayScore)
		}
		byName[c.Name] = got[i].DisplayScore
	}
	// Neutral 70 below the minimum baseline and for a flat baseline; strong
	// inputs must outscore weak ones.
	for _, name := range []string{"no data neutral", "stable baseline", "insufficient baseline"} {
		if byName[name] != 70 {
			t.Errorf("%s: score %d, want neutral 70", name, byName[name])
		}
	}
	if byName["strong"] <= byName["weak"] {
		t.Errorf("strong readiness %d, weak readiness %d, want strong > weak", byName["strong"], byName["weak"])
	}
}

func TestReadinessEvidenceMacroMatchesGolden(t *testing.T) {
	db, done := testDB(t)
	defer done()
	var golden readinessGoldenFile
	goldenfix.Read(t, "readiness_cases.json", &golden)
	if len(golden.Evidence) == 0 {
		t.Fatal("empty fixture")
	}
	for _, c := range golden.Evidence {
		t.Run(c.Name, func(t *testing.T) {
			d := c.Raw
			projection, err := db.morningReadinessProjection(t.Context(), &d)
			if err != nil {
				t.Fatal(err)
			}
			resp := health.RenderReadinessBriefing(d, "en", &projection, nil, nil)
			serving := ""
			if resp.ReadinessServing != nil {
				serving = resp.ReadinessServing.Status
			}
			got := fmt.Sprint(projection.RawScore, projection.DisplayScore, projection.Confidence, projection.CapReason, serving)
			want := fmt.Sprint(c.Want.RawScore, c.Want.DisplayScore, c.Want.Confidence, c.Want.CapReason, c.Want.Serving)
			if got != want {
				t.Fatalf("macro %s, golden %s", got, want)
			}
		})
	}
}
