package storage

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"health-receiver/internal/health"
)

// Every readiness cap reason the engine can produce, plus none and an unknown one.
var guidanceCapReasons = []string{"", "stress_headline", "sleep_debt_headline", "illness_suspicion_high", "illness_suspicion_moderate",
	"missing_same_day_evidence", "hrv_provisional", "hrv_sparse", "rhr_missing_overnight_hr_available", "sleep_quality_low", "future_unknown_reason"}

// The Go resolver is the oracle: the dbt macro must agree on the whole cross
// product of illness, energy verdict, readiness state and sleep confidence,
// including absent inputs, in every language.
func TestTodayGuidanceMacroMatchesGoResolver(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()

	energies := []*health.EnergyBank{nil, {}, {ActionVerdict: "push_hard", VerdictReason: "energy reason"},
		{ActionVerdict: "moderate", VerdictReason: "energy reason"}, {ActionVerdict: "active_recovery", VerdictReason: "energy reason"},
		{ActionVerdict: "rest"}, {ActionVerdict: "unknown_verdict", VerdictReason: "x"}, {ActionVerdict: "push_hard"}}
	var readinesses []*health.ReadinessServingState
	readinesses = append(readinesses, nil)
	for _, st := range []string{health.ReadinessServingFresh, health.ReadinessServingMissing, health.ReadinessServingStale,
		health.ReadinessServingDataAccruing, health.ReadinessServingLowCoverage, health.ReadinessServingCapped, ""} {
		for _, c := range []string{health.ReadinessConfidenceFinal, health.ReadinessConfidenceProvisional, health.ReadinessConfidenceLow, ""} {
			for _, reason := range guidanceCapReasons {
				readinesses = append(readinesses, &health.ReadinessServingState{Status: st, Confidence: c, Reason: reason})
			}
		}
	}
	illnesses := []*health.IllnessSuspicion{nil, {Confidence: ""}, {Confidence: "low"}, {Confidence: health.IllnessConfidenceModerate}, {Confidence: health.IllnessConfidenceHigh}}
	sleeps := []*health.SleepQualityBreakdown{nil, {Confidence: health.SleepQualityConfidenceFinal}, {Confidence: health.SleepQualityConfidencePartial},
		{Confidence: health.SleepQualityConfidenceMissing}, {Confidence: health.SleepQualityConfidenceLow}, {Confidence: ""}}

	var inputs []TodayGuidanceInput
	for _, e := range energies {
		for _, r := range readinesses {
			for _, i := range illnesses {
				for _, s := range sleeps {
					inputs = append(inputs, TodayGuidanceInput{Energy: e, Readiness: r, Illness: i, Sleep: s})
				}
			}
		}
	}
	for _, lang := range []string{"en", "ru", "sr"} {
		ls := health.GetStrings(lang)
		got, err := db.ResolveTodayGuidance(ctx, ls, inputs...)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(inputs) {
			t.Fatalf("got %d rows for %d inputs", len(got), len(inputs))
		}
		actions := map[string]bool{}
		for n, in := range inputs {
			want := oracleResolveDashboardTodayGuidance(in.Energy, in.Readiness, in.Illness, in.Sleep, ls)
			if want == nil {
				if got[n] != nil {
					t.Fatalf("%s case %d: macro returned guidance, Go nil", lang, n)
				}
				continue
			}
			if got[n] == nil {
				t.Fatalf("%s case %d: macro nil, Go %+v", lang, n, want)
			}
			if !reflect.DeepEqual(got[n].Guidance, want) {
				t.Fatalf("%s case %d (%s): macro %+v, Go %+v", lang, n, describeGuidanceInput(in), got[n].Guidance, want)
			}
			actions[want.Action] = true
		}
		if len(actions) != 5 { // four verdicts and the unknown-verdict passthrough
			t.Fatalf("cross product did not reach all actions: %v", actions)
		}
	}
}

func describeGuidanceInput(in TodayGuidanceInput) string {
	s := fmt.Sprintf("energy=%v", in.Energy)
	if in.Readiness != nil {
		s += fmt.Sprintf(" readiness=%+v", *in.Readiness)
	}
	if in.Illness != nil {
		s += " illness=" + in.Illness.Confidence
	}
	if in.Sleep != nil {
		s += " sleep=" + in.Sleep.Confidence
	}
	return s
}

// Explainability: the cap flags say which rule moved the action.
func TestTodayGuidanceMacroExplainsCaps(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	fresh := &health.ReadinessServingState{Status: health.ReadinessServingFresh, Confidence: health.ReadinessConfidenceFinal}
	final := &health.SleepQualityBreakdown{Confidence: health.SleepQualityConfidenceFinal}
	energy := &health.EnergyBank{ActionVerdict: "push_hard", VerdictReason: "r"}
	got, err := db.ResolveTodayGuidance(context.Background(), health.GetStrings("en"),
		TodayGuidanceInput{Energy: energy, Readiness: fresh, Sleep: final},
		TodayGuidanceInput{Energy: energy, Readiness: fresh, Illness: &health.IllnessSuspicion{Confidence: "high"}, Sleep: final},
		TodayGuidanceInput{Energy: energy, Readiness: &health.ReadinessServingState{Status: "stale"}, Sleep: final},
		TodayGuidanceInput{Energy: energy, Readiness: fresh, Sleep: &health.SleepQualityBreakdown{Confidence: "low"}})
	if err != nil {
		t.Fatal(err)
	}
	if d := got[0]; d.Guidance.Action != "push_hard" || d.ReadinessCapped || d.SleepCapped || d.ReasonLocked || d.ReasonCode != "energy" {
		t.Fatalf("uncapped: %+v", d)
	}
	if d := got[1]; d.Guidance.Action != "rest" || d.IllnessCap != "rest" || !d.ReasonLocked || d.BaseAction != "push_hard" {
		t.Fatalf("illness: %+v", d)
	}
	if d := got[2]; !d.ReadinessCapped || d.ReasonCode != "readiness_pending" {
		t.Fatalf("readiness: %+v", d)
	}
	if d := got[3]; !d.SleepCapped || d.ReasonCode != "sleep_low" {
		t.Fatalf("sleep: %+v", d)
	}
}

// Fallback thresholds (80/50) and evidence domain come from the existing
// daily_decision_boundary macro; it must agree with BuildDailyDecision, and the
// decision identity must not change when the macro supplies the guidance.
func TestDecisionBoundaryMacroMatchesGo(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	str := func(s string) *string { return &s }

	var rows []DecisionBoundaryInput
	var resps []*health.BriefingResponse
	for _, readiness := range []int{0, 49, 50, 79, 80, 100} {
		for _, bank := range []*string{nil, str(""), str("push_hard"), str("rest")} {
			for _, guidance := range []*string{nil, str("moderate"), str("rest")} {
				for _, illness := range []*string{nil, str("low"), str("moderate"), str("high")} {
					for _, sleep := range []*string{nil, str("final"), str("partial")} {
						resp := &health.BriefingResponse{Date: "2026-12-07", ReadinessToday: readiness, ReadinessTip: "tip"}
						if bank != nil {
							resp.EnergyBank = &health.EnergyBank{ActionVerdict: *bank}
						}
						if guidance != nil {
							resp.TodayGuidance = &health.DashboardTodayGuidance{Action: *guidance, Reason: "g"}
						}
						if illness != nil {
							resp.IllnessSuspicion = &health.IllnessSuspicion{Confidence: *illness}
						}
						if sleep != nil {
							resp.SleepQuality = &health.SleepQualityBreakdown{Confidence: *sleep}
						}
						rows = append(rows, DecisionBoundaryInput{Ord: len(rows), Readiness: readiness, GuidanceAction: guidance, BankAction: bank, Illness: illness, Sleep: sleep})
						resps = append(resps, resp)
					}
				}
			}
		}
	}
	got, err := db.DecisionBoundaries(ctx, rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(rows) {
		t.Fatalf("got %d for %d", len(got), len(rows))
	}
	for n, resp := range resps {
		want := health.BuildDailyDecision(resp)
		if got[n].Mode != want.Mode || len(want.EvidenceDomains) != 1 || got[n].Domain != want.EvidenceDomains[0] {
			t.Fatalf("case %d: macro %+v, Go mode=%s domains=%v", n, got[n], want.Mode, want.EvidenceDomains)
		}
	}
}

// dailyDecisionID must be identical whether TodayGuidance came from the Go
// resolver or from the macro, for every cross-product input.
func TestDailyDecisionIDUnchangedByMacroGuidance(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ls := health.GetStrings("en")
	var inputs []TodayGuidanceInput
	for _, action := range []string{"push_hard", "moderate", "active_recovery", "rest"} {
		for _, r := range []*health.ReadinessServingState{nil, {Status: "fresh", Confidence: "final"}, {Status: "fresh", Confidence: "provisional"}} {
			for _, i := range []*health.IllnessSuspicion{nil, {Confidence: "moderate"}, {Confidence: "high"}} {
				for _, s := range []*health.SleepQualityBreakdown{nil, {Confidence: "final"}, {Confidence: "partial"}, {Confidence: "low"}} {
					inputs = append(inputs, TodayGuidanceInput{Energy: &health.EnergyBank{ActionVerdict: action, VerdictReason: "why", VerdictLabel: "L"}, Readiness: r, Illness: i, Sleep: s})
				}
			}
		}
	}
	got, err := db.ResolveTodayGuidance(context.Background(), ls, inputs...)
	if err != nil {
		t.Fatal(err)
	}
	for n, in := range inputs {
		build := func(g *health.DashboardTodayGuidance) *health.DailyDecision {
			return health.BuildDailyDecision(&health.BriefingResponse{Date: "2026-12-07", ReadinessToday: 70, ReadinessConfidence: "final",
				EnergyBank: in.Energy, IllnessSuspicion: in.Illness, SleepQuality: in.Sleep, TodayGuidance: g,
				Headline: &health.HeadlineSignal{Key: "k", Severity: "info"}})
		}
		want := build(oracleResolveDashboardTodayGuidance(in.Energy, in.Readiness, in.Illness, in.Sleep, ls))
		if have := build(got[n].Guidance); have.ID != want.ID || !reflect.DeepEqual(have, want) {
			t.Fatalf("case %d: decision differs: %+v vs %+v", n, have, want)
		}
	}
}
