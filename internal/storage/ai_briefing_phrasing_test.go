package storage

import (
	"testing"

	"health-receiver/internal/ai"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

func TestInsightPhrasingDisabledByDefault(t *testing.T) {
	t.Setenv("HEALTH_INSIGHT_PHRASING_ENABLED", "")
	if InsightPhrasingEnabled() {
		t.Fatal("AI phrasing must ship disabled")
	}
	t.Setenv("HEALTH_INSIGHT_PHRASING_ENABLED", "1")
	if !InsightPhrasingEnabled() {
		t.Fatal("flag =1 must enable")
	}
}

func TestPhrasingHashChangesWithRenderedFindings(t *testing.T) {
	res := &insight.Result{PolicyRev: "p1", Findings: []insight.ResultFinding{{FindingKey: "signal_hrv", Metrics: []string{"hrv"}}}}
	rev := &InsightDayRevision{Date: "2026-12-07", Result: res, Source: insight.SourceExact}
	build := func(f health.InsightFinding, action string) string {
		view := &insight.View{Verdict: &health.InsightVerdict{State: "ready", Mode: "rest", Action: &health.InsightAction{ID: "a", Text: action}}, Findings: []health.InsightFinding{f}}
		in, ok := BuildPhrasingInput(view, rev, "ru")
		if !ok {
			t.Fatal("no input")
		}
		return in.Hash()
	}
	base := health.InsightFinding{Key: "signal_hrv", Direction: "below", Text: "ВСР ниже обычного", Detail: "−0,3–+0,3°"}
	h := build(base, "Прогулка")
	if build(base, "Прогулка") != h {
		t.Fatal("hash not stable")
	}
	signed := base
	signed.Detail = "+0,3–+0,3°"
	dir := base
	dir.Direction = "above"
	for name, got := range map[string]string{
		"detail sign": build(signed, "Прогулка"), "direction": build(dir, "Прогулка"), "action": build(base, "Сон"),
	} {
		if got == h {
			t.Errorf("%s did not change the hash", name)
		}
	}
}

func TestPhrasingHashObservedValueAndMixedSoWhat(t *testing.T) {
	build := func(value float64, kind, direction string) ai.PhrasingInput {
		res := &insight.Result{PolicyRev: "p1", Findings: []insight.ResultFinding{{FindingKey: "signal_hrv", Kind: kind, Metrics: []string{"hrv"}, Values: map[string]any{"value": value}}}}
		rev := &InsightDayRevision{Date: "2026-12-07", Result: res, Source: insight.SourceExact}
		view := &insight.View{Verdict: &health.InsightVerdict{State: "ready", Mode: "rest"},
			Findings: []health.InsightFinding{{Key: "signal_hrv", Direction: direction, Text: "ВСР ниже обычного", Detail: "45–60 мс"}}}
		in, ok := BuildPhrasingInput(view, rev, "ru")
		if !ok {
			t.Fatal("no input")
		}
		return in
	}
	a, b := build(38, "signal", "below"), build(37, "signal", "below")
	if a.Findings[0].Observed == "" || a.Hash() == b.Hash() {
		t.Fatalf("observed value must change the hash: %q", a.Findings[0].Observed)
	}
	if a.Findings[0].SoWhat == "" {
		t.Fatal("below must carry its so-what")
	}
	if m := build(38, "combined", "mixed"); m.Findings[0].SoWhat != "" {
		t.Fatalf("mixed must not carry a so-what: %q", m.Findings[0].SoWhat)
	}
}
