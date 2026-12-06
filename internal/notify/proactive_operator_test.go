package notify

import (
	"context"
	"testing"

	"health-receiver/internal/storage"
)

// Data-quality and calibration messages describe the installation, so
// only the operator profile may receive them.
func TestOperatorOnlyProductionRules(t *testing.T) {
	registryMu.Lock()
	defer registryMu.Unlock()
	want := map[string]bool{
		"weekly_digest":               true,
		"energy_backfill":             true,
		"stress_validation_validated": true,
	}
	seen := map[string]bool{}
	for _, p := range registry {
		if want[p.Name] {
			seen[p.Name] = true
			if !p.OperatorOnly {
				t.Errorf("rule %q must be OperatorOnly", p.Name)
			}
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("rule %q is not registered", name)
		}
	}
}

func TestFireOneSkipsOperatorOnlyRuleForOtherProfiles(t *testing.T) {
	for _, tc := range []struct {
		name     string
		operator bool
		want     bool
	}{
		{name: "non-operator profile", operator: false, want: false},
		{name: "operator profile", operator: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			rule := ProactiveNotification{
				Name:         "operator_only_probe",
				HourOfDay:    -1,
				OperatorOnly: true,
				Eligible: func(context.Context, *storage.DB, Config) (bool, string) {
					called = true
					return false, "probe"
				},
				Render: func(context.Context, *storage.DB, Config, string) (string, error) {
					t.Fatal("render must not run")
					return "", nil
				},
			}
			fireOne(nil, Config{Timezone: "UTC", Operator: tc.operator}, "", rule)
			if called != tc.want {
				t.Fatalf("eligibility called = %v, want %v", called, tc.want)
			}
		})
	}
}

func TestFireOneRunsOrdinaryRuleForEveryProfile(t *testing.T) {
	called := false
	rule := ProactiveNotification{
		Name:      "ordinary_probe",
		HourOfDay: -1,
		Eligible: func(context.Context, *storage.DB, Config) (bool, string) {
			called = true
			return false, "probe"
		},
		Render: func(context.Context, *storage.DB, Config, string) (string, error) { return "", nil },
	}
	fireOne(nil, Config{Timezone: "UTC"}, "", rule)
	if !called {
		t.Fatal("ordinary rule eligibility was not evaluated")
	}
}
