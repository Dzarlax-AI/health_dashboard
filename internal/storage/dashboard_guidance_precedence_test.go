package storage

import (
	"context"
	"testing"

	"health-receiver/internal/health"
)

// macroGuidance resolves one input through the today_guidance_v1 macro.
func macroGuidance(t *testing.T, db *DB, energy *health.EnergyBank, readiness *health.ReadinessServingState, illness *health.IllnessSuspicion, sleep *health.SleepQualityBreakdown, ls health.LangStrings) *health.DashboardTodayGuidance {
	t.Helper()
	got, err := db.ResolveTodayGuidance(context.Background(), ls, TodayGuidanceInput{Energy: energy, Readiness: readiness, Illness: illness, Sleep: sleep})
	if err != nil {
		t.Fatal(err)
	}
	if got[0] == nil {
		return nil
	}
	return got[0].Guidance
}

func servingState(status, confidence string) *health.ReadinessServingState {
	return &health.ReadinessServingState{Status: status, Confidence: confidence}
}

func finalSleepQuality(score int) *health.SleepQualityBreakdown {
	return &health.SleepQualityBreakdown{ScorePct: &score, Confidence: health.SleepQualityConfidenceFinal}
}

func TestTodayGuidanceMacroPrecedence(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ls := health.GetStrings("en")
	tests := []struct {
		name       string
		energy     *health.EnergyBank
		readiness  *health.ReadinessServingState
		illness    *health.IllnessSuspicion
		sleep      *health.SleepQualityBreakdown
		wantAction string
		wantConf   string
		wantReason string
	}{
		{
			name:       "fresh evidence preserves push hard",
			energy:     &health.EnergyBank{ActionVerdict: "push_hard", VerdictReason: "Bank and HRV support a hard day."},
			readiness:  servingState(health.ReadinessServingFresh, health.ReadinessConfidenceFinal),
			sleep:      finalSleepQuality(88),
			wantAction: "push_hard",
			wantConf:   health.ReadinessConfidenceFinal,
			wantReason: "Bank and HRV support a hard day.",
		},
		{
			name:       "provisional readiness caps push hard",
			energy:     &health.EnergyBank{ActionVerdict: "push_hard", VerdictReason: "Bank is charged."},
			readiness:  servingState(health.ReadinessServingDataAccruing, health.ReadinessConfidenceProvisional),
			sleep:      finalSleepQuality(88),
			wantAction: "moderate",
			wantConf:   health.ReadinessConfidenceProvisional,
			wantReason: ls["dashboard_guidance_reason_readiness_pending"],
		},
		{
			name:       "partial sleep caps push hard",
			energy:     &health.EnergyBank{ActionVerdict: "push_hard", VerdictReason: "Bank is charged."},
			readiness:  servingState(health.ReadinessServingFresh, health.ReadinessConfidenceFinal),
			sleep:      &health.SleepQualityBreakdown{DurationPct: 88, Confidence: health.SleepQualityConfidencePartial},
			wantAction: "moderate",
			wantConf:   health.ReadinessConfidenceProvisional,
			wantReason: ls["dashboard_guidance_reason_sleep_partial"],
		},
		{
			name:       "missing sleep uses the plain missing-sleep reason",
			energy:     &health.EnergyBank{ActionVerdict: "push_hard", VerdictReason: "Bank is charged."},
			readiness:  servingState(health.ReadinessServingFresh, health.ReadinessConfidenceFinal),
			sleep:      &health.SleepQualityBreakdown{Confidence: health.SleepQualityConfidenceMissing},
			wantAction: "moderate",
			wantConf:   health.ReadinessConfidenceLow,
			wantReason: ls["dashboard_guidance_reason_sleep_missing"],
		},
		{
			name:       "uncapped moderate keeps the energy reason with partial sleep",
			energy:     &health.EnergyBank{ActionVerdict: "moderate", VerdictReason: "Energy is about average."},
			readiness:  servingState(health.ReadinessServingFresh, health.ReadinessConfidenceFinal),
			sleep:      &health.SleepQualityBreakdown{DurationPct: 88, Confidence: health.SleepQualityConfidencePartial},
			wantAction: "moderate",
			wantConf:   health.ReadinessConfidenceProvisional,
			wantReason: "Energy is about average.",
		},
		{
			name:       "uncapped moderate keeps the energy reason with pending readiness",
			energy:     &health.EnergyBank{ActionVerdict: "moderate", VerdictReason: "Energy is about average."},
			readiness:  servingState(health.ReadinessServingDataAccruing, health.ReadinessConfidenceProvisional),
			sleep:      finalSleepQuality(88),
			wantAction: "moderate",
			wantConf:   health.ReadinessConfidenceProvisional,
			wantReason: "Energy is about average.",
		},
		{
			name:       "uncapped rest keeps the energy reason when sleep is missing",
			energy:     &health.EnergyBank{ActionVerdict: "active_recovery", VerdictReason: "Energy is low."},
			readiness:  servingState(health.ReadinessServingFresh, health.ReadinessConfidenceFinal),
			sleep:      nil,
			wantAction: "active_recovery",
			wantConf:   health.ReadinessConfidenceLow,
			wantReason: "Energy is low.",
		},
		{
			name:       "moderate illness wins",
			energy:     &health.EnergyBank{ActionVerdict: "push_hard", VerdictReason: "Bank is charged."},
			readiness:  servingState(health.ReadinessServingFresh, health.ReadinessConfidenceFinal),
			illness:    &health.IllnessSuspicion{Confidence: health.IllnessConfidenceModerate},
			sleep:      finalSleepQuality(88),
			wantAction: "active_recovery",
			wantConf:   health.ReadinessConfidenceProvisional,
			wantReason: "Bank is charged.",
		},
		{
			name:       "high illness forces rest",
			energy:     &health.EnergyBank{ActionVerdict: "push_hard", VerdictReason: "Bank is charged."},
			readiness:  servingState(health.ReadinessServingFresh, health.ReadinessConfidenceFinal),
			illness:    &health.IllnessSuspicion{Confidence: health.IllnessConfidenceHigh},
			sleep:      finalSleepQuality(88),
			wantAction: "rest",
			wantConf:   health.ReadinessConfidenceLow,
			wantReason: "Bank is charged.",
		},
		{
			name:       "existing rest is never promoted",
			energy:     &health.EnergyBank{ActionVerdict: "rest", VerdictReason: "Bank is depleted."},
			readiness:  servingState(health.ReadinessServingFresh, health.ReadinessConfidenceFinal),
			sleep:      finalSleepQuality(88),
			wantAction: "rest",
			wantConf:   health.ReadinessConfidenceFinal,
			wantReason: "Bank is depleted.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := macroGuidance(t, db, tt.energy, tt.readiness, tt.illness, tt.sleep, health.GetStrings("en"))
			if got == nil {
				t.Fatal("guidance = nil")
			}
			if got.Action != tt.wantAction {
				t.Fatalf("action = %q, want %q", got.Action, tt.wantAction)
			}
			if got.Confidence != tt.wantConf {
				t.Fatalf("confidence = %q, want %q", got.Confidence, tt.wantConf)
			}
			if got.Reason != tt.wantReason {
				t.Fatalf("reason = %q, want %q", got.Reason, tt.wantReason)
			}
			if got.Label == "" || got.Summary == "" || got.Reason == "" {
				t.Fatalf("localized guidance incomplete: %+v", got)
			}
		})
	}
}

func TestTodayGuidanceMacroWithoutEnergyIsUnavailable(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	if got := macroGuidance(t, db, nil, servingState(health.ReadinessServingFresh, health.ReadinessConfidenceFinal), nil, finalSleepQuality(90), health.GetStrings("en")); got != nil {
		t.Fatalf("guidance = %+v, want nil without health.EnergyBank", got)
	}
}

func TestTodayGuidanceMacroIllnessReasonHasPriority(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const safetyReason = "Illness-like signals triggered a conservative safety cap."
	got := macroGuidance(t, db,
		&health.EnergyBank{ActionVerdict: "rest", VerdictReason: safetyReason},
		servingState(health.ReadinessServingMissing, health.ReadinessConfidenceLow),
		&health.IllnessSuspicion{Confidence: health.IllnessConfidenceHigh},
		&health.SleepQualityBreakdown{Confidence: health.SleepQualityConfidenceMissing},
		health.GetStrings("en"),
	)
	if got == nil {
		t.Fatal("guidance = nil")
	}
	if got.Reason != safetyReason {
		t.Fatalf("reason = %q, want illness safety reason %q", got.Reason, safetyReason)
	}
}
