package storage

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

// The readiness macros against results pinned from the former Go formulas
// (ComputeReadinessScore, computeReadinessWithEvidence). The fixture
// experiments/dbt_metrics/fixtures/golden/readiness_cases.json was generated
// once before those formulas were deleted and holds every input and result.
// A case without a score (formula 4: fewer than two components) pins status
// no_components / insufficient_components and want 0 (never served).
type readinessGoldenFile struct {
	Score []struct {
		Name            string
		HRV, RHR, Sleep []float64
		Want            int
		Status          string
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
			Status       string `json:"status"`
		}
	} `json:"evidence"`
}

var updateReadinessGolden = flag.Bool("update-readiness-golden", false, "rewrite the want values of readiness_cases.json from the readiness_score_v4 macro")

// patchReadinessGolden rewrites only the want (and status) of each case of one
// section of readiness_cases.json; inputs and key order are kept.
func patchReadinessGolden(t *testing.T, section string, wants []map[string]any) {
	t.Helper()
	path := filepath.Join(goldenfix.Dir(), "readiness_cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string][]map[string]any
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file[section]) != len(wants) {
		t.Fatalf("%d cases, %d wants", len(file[section]), len(wants))
	}
	for i, w := range wants {
		delete(file[section][i], "status")
		file[section][i]["want"] = w["want"]
		if w["status"] != "" {
			file[section][i]["status"] = w["status"]
		}
	}
	if err := goldenfix.Write("readiness_cases.json", file); err != nil {
		t.Fatal(err)
	}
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
	if *updateReadinessGolden {
		wants := make([]map[string]any, len(got))
		for i, g := range got {
			wants[i] = map[string]any{"want": g.DisplayScore, "status": ""}
			if !g.HasScore() {
				wants[i] = map[string]any{"want": 0, "status": g.Status}
			}
		}
		patchReadinessGolden(t, "score", wants)
		return
	}
	byName := map[string]int{}
	for i, c := range golden.Score {
		if got[i].DisplayScore != c.Want || (c.Status != "" && got[i].Status != c.Status) || (c.Status == "" && !got[i].HasScore()) {
			t.Errorf("%s: macro score %d (%s), golden %d (%s)", c.Name, got[i].DisplayScore, got[i].Status, c.Want, c.Status)
		}
		if got[i].DisplayScore < 0 || got[i].DisplayScore > 100 {
			t.Errorf("%s: score %d out of bounds", c.Name, got[i].DisplayScore)
		}
		byName[c.Name] = got[i].DisplayScore
	}
	// No component: no score, never a neutral 70. A flat baseline scores 70.
	// Strong inputs must outscore weak ones.
	for _, name := range []string{"no data neutral", "insufficient baseline"} {
		if byName[name] != 0 {
			t.Errorf("%s: score %d, want no score", name, byName[name])
		}
	}
	if byName["stable baseline"] != 70 {
		t.Errorf("stable baseline: score %d, want 70", byName["stable baseline"])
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
	var evidenceWants []map[string]any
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
			status := ""
			if !projection.HasScore() {
				status = projection.Status
			}
			if *updateReadinessGolden {
				evidenceWants = append(evidenceWants, map[string]any{"status": status, "want": map[string]any{
					"raw_score": projection.RawScore, "display_score": projection.DisplayScore, "confidence": projection.Confidence,
					"cap_reason": projection.CapReason, "serving": serving}})
				return
			}
			got := fmt.Sprint(projection.RawScore, projection.DisplayScore, projection.Confidence, projection.CapReason, serving, status)
			want := fmt.Sprint(c.Want.RawScore, c.Want.DisplayScore, c.Want.Confidence, c.Want.CapReason, c.Want.Serving, c.Want.Status)
			if got != want {
				t.Fatalf("macro %s, golden %s", got, want)
			}
		})
	}
	if *updateReadinessGolden {
		// The status of a case without a score sits inside its want object.
		for _, w := range evidenceWants {
			if w["status"] != "" {
				w["want"].(map[string]any)["status"] = w["status"]
			}
			w["status"] = ""
		}
		patchReadinessGolden(t, "evidence", evidenceWants)
	}
}
