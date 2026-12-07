package health

import "testing"

func TestAISuppressPushHard(t *testing.T) {
	tests := []struct {
		name  string
		flags []string
		want  bool
	}{
		{"nil flags", nil, false},
		{"empty flags", []string{}, false},
		{"only acute_stress", []string{"acute_stress"}, false},
		{"only sustained_load", []string{"sustained_load"}, false},
		{"only rebound", []string{"parasympathetic_rebound"}, false},
		{"illness suppresses", []string{"illness_signature"}, true},
		{"recovery_debt suppresses", []string{"recovery_debt"}, true},
		{"mix with illness", []string{"acute_stress", "illness_signature"}, true},
		{"mix with debt", []string{"sustained_load", "recovery_debt"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := AISuppressPushHard(tt.flags); got != tt.want {
				t.Errorf("AISuppressPushHard(%v) = %v, want %v", tt.flags, got, tt.want)
			}
		})
	}
}
