package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"health-receiver/internal/explain"
	"health-receiver/internal/health"
)

func TestExplanationUnknownKeyIsStandard404(t *testing.T) {
	mux := http.NewServeMux()
	h := &Handler{}
	mux.HandleFunc("GET /api/explanations/{key}", h.explanation)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/explanations/not_a_key?date=2026-12-05", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] == "" {
		t.Fatalf("error envelope %q (%v)", rec.Body.String(), err)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
}

func energyExplanationBody(t *testing.T, bank *health.EnergyBank) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/explanations/energy?lang=en", nil)
	(&Handler{}).presentBriefingExplanation(rec, req, explain.KeyEnergy, "", "en", &health.BriefingResponse{Date: "2026-12-05", EnergyBank: bank})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// The restore row and the formula inputs come from the same calculation as the
// bank the briefing selected, so they are shown when the bank carries them.
func TestEnergyExplanationUsesRestoreAndInputsOfTheSelectedBank(t *testing.T) {
	restore := 22
	body := energyExplanationBody(t, &health.EnergyBank{
		Capacity: 61, Current: 41, DrainSoFar: 20, ActionVerdict: "moderate",
		RestoreDelta: &restore, SnapshotComponents: map[string]float64{"sleep_total_h": 6.4},
	})
	for _, want := range []string{"Restored overnight by sleep", "Sleep counted"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
}

// When the selected calculation carries no restore or inputs (for example the
// rollout bank without components), no number of another calculation fills in.
func TestEnergyExplanationOmitsRestoreAndInputsTheBankDoesNotCarry(t *testing.T) {
	body := energyExplanationBody(t, &health.EnergyBank{Capacity: 61, Current: 41, DrainSoFar: 20, ActionVerdict: "moderate"})
	for _, absent := range []string{"Restored overnight by sleep", "Sleep counted", "Active energy today"} {
		if strings.Contains(body, absent) {
			t.Errorf("unexpected %q in %s", absent, body)
		}
	}
	if !strings.Contains(body, "Used up by activity and stress") {
		t.Errorf("level 2 drain row must still render: %s", body)
	}
}
