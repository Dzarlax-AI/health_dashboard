package storage

import (
	"testing"

	"health-receiver/internal/health"
)

func TestStressNumberAndAlarmOnlyWithAnIndex(t *testing.T) {
	v, four, two := 1.5, 4, 2
	cases := []struct {
		name      string
		today     bool
		stress    *float64
		rest      *int
		flags     []string
		state     string
		elevated  bool
		hasNumber bool
	}{
		{name: "index", stress: &v, rest: &four, flags: []string{"stress_elevated"}, state: StressStateIndex, elevated: true, hasNumber: true},
		{name: "past day, too few rest hours", stress: &v, rest: &two, flags: []string{"stress_elevated"}, state: StressStateInsufficient},
		{name: "past day, no rest count", stress: &v, flags: []string{"stress_elevated"}, state: StressStateInsufficient},
		{name: "cold baseline", stress: &v, rest: &two, flags: []string{"stress_cold_baseline", "stress_elevated"}, state: StressStateColdBaseline},
		{name: "today, enough rest hours but no number yet", today: true, rest: &four, state: StressStateInsufficient},
		{name: "today, no rest hours", today: true, state: StressStateAccruing},
		{name: "today, some rest hours", today: true, rest: &two, state: StressStatePreliminary},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sig := health.DaySignals{DayStress: tc.stress, RestHours: tc.rest}
			sig.StressState = gridStressState(tc.today, sig.DayStress, sig.RestHours, tc.flags)
			finishStressState(&sig, tc.flags)
			if sig.StressState != tc.state || sig.StressElevated != tc.elevated || (sig.DayStress != nil) != tc.hasNumber {
				t.Fatalf("got state %s elevated %v number %v", sig.StressState, sig.StressElevated, sig.DayStress)
			}
		})
	}
}
