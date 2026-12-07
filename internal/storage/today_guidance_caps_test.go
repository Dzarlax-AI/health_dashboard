package storage

import (
	"context"
	"strings"
	"testing"

	"health-receiver/internal/health"
)

// Golden table, independent of the Go oracle: readiness_pending means data is really
// incomplete; a rule cap names itself through readiness_capped plus its cap key.
func TestTodayGuidanceMacroNamesReadinessCaps(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	cases := []struct {
		status, confidence, reason string
		code, capKey               string
	}{
		{"missing", "provisional", "missing_same_day_evidence", "readiness_pending", ""},
		{"missing", "final", "", "readiness_pending", ""},
		{"stale", "final", "", "readiness_pending", ""},
		{"data_accruing", "provisional", "hrv_provisional", "readiness_pending", ""},
		{"data_accruing", "provisional", "hrv_sparse", "readiness_pending", ""},
		{"low_coverage", "provisional", "sleep_quality_low", "readiness_pending", ""},
		{"capped", "provisional", "rhr_missing_overnight_hr_available", "readiness_pending", ""},
		{"capped", "provisional", "sleep_debt_headline", "readiness_capped", "sleep_debt_headline"},
		{"capped", "provisional", "stress_headline", "readiness_capped", "stress_headline"},
		{"capped", "provisional", "illness_suspicion_moderate", "readiness_capped", "illness_suspicion_moderate"},
		{"capped", "low", "illness_suspicion_high", "readiness_capped", "illness_suspicion_high"},
		{"capped", "provisional", "", "readiness_capped", "generic"},
		{"capped", "provisional", "future_unknown_reason", "readiness_capped", "generic"},
		{"fresh", "final", "", "energy", ""},
	}
	energy := &health.EnergyBank{ActionVerdict: "push_hard", VerdictReason: "energy reason"}
	final := &health.SleepQualityBreakdown{Confidence: health.SleepQualityConfidenceFinal}
	var inputs []TodayGuidanceInput
	for _, c := range cases {
		inputs = append(inputs, TodayGuidanceInput{Energy: energy, Sleep: final,
			Readiness: &health.ReadinessServingState{Status: c.status, Confidence: c.confidence, Reason: c.reason}})
	}
	for _, lang := range []string{"en", "ru", "sr"} {
		ls := health.GetStrings(lang)
		got, err := db.ResolveTodayGuidance(context.Background(), ls, inputs...)
		if err != nil {
			t.Fatal(err)
		}
		for n, c := range cases {
			d := got[n]
			if d.ReasonCode != c.code || d.CapKey != c.capKey {
				t.Fatalf("%s %+v: code %q cap %q", lang, c, d.ReasonCode, d.CapKey)
			}
			wantAction := "moderate"
			if c.code == "energy" {
				wantAction = "push_hard" // fresh+final keeps the action and the energy reason
			}
			if d.Guidance.Action != wantAction {
				t.Fatalf("%s %+v: action %s", lang, c, d.Guidance.Action)
			}
			switch c.code {
			case "readiness_capped":
				want := strings.ReplaceAll(ls["dashboard_guidance_reason_readiness_capped"], "{cap}", ls["dashboard_guidance_cap_"+c.capKey])
				if d.Guidance.Reason != want || strings.Contains(want, "{") {
					t.Fatalf("%s %+v: reason %q", lang, c, d.Guidance.Reason)
				}
			case "readiness_pending":
				if d.Guidance.Reason != ls["dashboard_guidance_reason_readiness_pending"] {
					t.Fatalf("%s %+v: reason %q", lang, c, d.Guidance.Reason)
				}
			default:
				if d.Guidance.Reason != "energy reason" {
					t.Fatalf("%s %+v: reason %q", lang, c, d.Guidance.Reason)
				}
			}
			if lang == "ru" && c.capKey == "sleep_debt_headline" && !strings.Contains(d.Guidance.Reason, "накопленный недосып") {
				t.Fatalf("ru sleep debt reason: %q", d.Guidance.Reason)
			}
		}
	}
}
