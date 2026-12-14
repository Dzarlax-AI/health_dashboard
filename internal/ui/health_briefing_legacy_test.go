package ui

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

func TestLegacyBriefingEnergyAdvice(t *testing.T) {
	for _, action := range []string{"push_hard", "moderate", health.InsufficientData} {
		bank := &health.EnergyBank{Current: 84, Capacity: 90, ActionVerdict: action, VerdictReason: "original", VerdictLabel: "Original", VerdictSeverity: health.VerdictSeverity(action)}
		original := *bank
		b := &health.BriefingResponse{EnergyBank: bank, TodayGuidance: &health.DashboardTodayGuidance{Action: "moderate", Label: "Moderate", Reason: "Partial sleep"}}
		w := httptest.NewRecorder()
		writeHealthBriefing(w, b, nil, &storage.StageTimings{}, time.Now())
		var legacy struct {
			Bank struct {
				Current  *int   `json:"current"`
				Capacity *int   `json:"capacity"`
				Drain    *int   `json:"drain_so_far"`
				Strain   *int   `json:"strain"`
				Stress   *int   `json:"stress"`
				Action   string `json:"action_verdict"`
				Reason   string `json:"verdict_reason"`
				Label    string `json:"verdict_label"`
				Severity string `json:"verdict_severity"`
			} `json:"energy_bank"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &legacy); err != nil {
			t.Fatal(err)
		}
		got := legacy.Bank
		if got.Current == nil || *got.Current != 84 || got.Capacity == nil || *got.Capacity != 90 || got.Drain == nil || got.Strain == nil || got.Stress == nil {
			t.Fatal("required Energy fields missing or changed")
		}
		if action == health.InsufficientData {
			if got.Action != action || got.Reason != "original" {
				t.Fatal("insufficient bank gained advice")
			}
		} else if got.Action != "moderate" || got.Label != "Moderate" || got.Reason != "Partial sleep" || got.Severity != health.VerdictSeverity("moderate") {
			t.Fatalf("legacy advice mismatch: %+v", got)
		}
		if bank.ActionVerdict != original.ActionVerdict || bank.VerdictReason != original.VerdictReason {
			t.Fatal("source bank changed")
		}
	}
}
