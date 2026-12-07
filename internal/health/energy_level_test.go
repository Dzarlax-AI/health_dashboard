package health

import "testing"

func TestEnergyBankLevelReadsDisplayBand(t *testing.T) {
	bank := &EnergyBank{Current: 75, DisplayBand: "critical"}
	if got := bank.Level(); got != "critical" {
		t.Fatalf("Level() = %q, want the stored band critical", got)
	}
}

// Go holds no band thresholds: a bank the energy_display_v1 macro has not
// evaluated has no band.
func TestEnergyBankLevelWithoutMacroBandIsEmpty(t *testing.T) {
	for _, current := range []int{100, 70, 40, 20, 0} {
		if got := (&EnergyBank{Current: current}).Level(); got != "" {
			t.Fatalf("Level() at %d = %q, want empty", current, got)
		}
	}
	if got := (*EnergyBank)(nil).Level(); got != "" {
		t.Fatalf("nil Level() = %q, want empty", got)
	}
}
