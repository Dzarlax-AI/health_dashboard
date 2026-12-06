package insight

import (
	"encoding/json"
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
		if strings.ContainsAny(v.Verdict.Reason, "0123456789") && !strings.Contains(v.Verdict.Reason, v.Findings[0].Text) {
			// the signal reason may name the metric but never the ring number
			if strings.Contains(v.Verdict.Reason, "65") {
				t.Fatalf("%s: reason must not carry ring numbers: %q", lang, v.Verdict.Reason)
			}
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

func TestApplySnapshotKeepsDestinationsAndDropsAI(t *testing.T) {
	v := renderLang(t, "en", SourceExact, syntheticResult())
	snap := &health.DailyInsightSnapshot{Date: "2026-12-06", Domains: []health.DailyInsightDomain{{Key: "recovery"}}}
	ApplySnapshot(snap, v, false)
	if snap.Primary.Title != v.Verdict.Title || snap.Primary.Fallback {
		t.Fatalf("primary not overlaid: %+v", snap.Primary)
	}
	if snap.AIInsight != nil {
		t.Fatal("AI text must be cleared")
	}
	b, _ := json.Marshal(snap)
	if !strings.Contains(string(b), `"primary"`) {
		t.Fatal("snapshot JSON lost primary")
	}
}
