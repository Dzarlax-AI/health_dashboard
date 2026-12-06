package storage

import "testing"

// The rollout bank is the calculation the briefing selects; its components
// travel with it so the energy explanation never reads another snapshot.
func TestRolloutCurrentEnergyCarriesTheBanksOwnNumbers(t *testing.T) {
	cur := rolloutCurrentEnergy("2026-12-05", BankResult{
		Bank: 41, TodayDrain: 20, TodayRestore: 22, FormulaVersion: 2, Flags: []string{"imputed_sleep"},
		Components: map[string]float64{"sleep_total_h": 6.4},
	})
	if cur.Bank != 41 || cur.DrainDelta != 20 || cur.RestoreDelta != 22 || cur.Components["sleep_total_h"] != 6.4 {
		t.Fatalf("rollout energy dropped bank numbers: %+v", cur.LatestEnergySnapshot)
	}
}
