package health

import "testing"

func TestEnergyBankLevelReadsDisplayBand(t *testing.T) {
	// A macro-produced band wins over the fallback thresholds.
	bank := &EnergyBank{Current: 75, DisplayBand: "critical"}
	if got := bank.Level(); got != "critical" {
		t.Fatalf("Level() = %q, want the stored band critical", got)
	}
}

func TestEnergyBankLevelFallbackThresholds(t *testing.T) {
	cases := map[int]string{100: "good", 70: "good", 69: "medium", 40: "medium", 39: "low", 20: "low", 19: "critical", 0: "critical"}
	for current, want := range cases {
		if got := (&EnergyBank{Current: current}).Level(); got != want {
			t.Fatalf("Level() at %d = %q, want %q", current, got, want)
		}
	}
	if got := (*EnergyBank)(nil).Level(); got != "" {
		t.Fatalf("nil Level() = %q, want empty", got)
	}
}
