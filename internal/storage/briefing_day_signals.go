package storage

import (
	"context"
	"log"

	"health-receiver/internal/health"
)

// attachBriefingDaySignals adds the unified grid day (phase 4) to the briefing
// and makes EnergyBank.Strain / Stress show the same numbers, so the briefing,
// MCP and the released clients never see two values of load or stress.
//
// It runs after every computation of the briefing: the energy bank, the
// verdict, its reason and components, the guidance and the daily decision have
// already read the legacy formula 4 strain/stress, and they keep doing so.
// Only the presented fields change here.
//
// A failed grid read leaves the briefing as it was (no day_signals, legacy
// numbers): the grid is an addition, not a reason to fail the briefing.
func (s *DB) attachBriefingDaySignals(ctx context.Context, resp *health.BriefingResponse) {
	sig, err := s.GridLatestDaySignals(ctx)
	if err != nil {
		log.Printf("[GRID] briefing day signals: %v", err)
		return
	}
	resp.DaySignals = sig
	applyGridBankSignals(resp.EnergyBank, resp.Date, sig)
}

// applyGridBankSignals replaces the presented strain of the bank with the grid
// load of the bank's own day: load_pct rounded (half away from zero), else
// load_f4. Strain is a plain int the released iOS app decodes as required Int,
// so where the grid has no load for that day the formula-4 strain (the same
// notion, activity load) stays. Stress is not touched (night stress).
func applyGridBankSignals(bank *health.EnergyBank, date string, sig *health.DaySignals) {
	if bank == nil || sig == nil {
		return
	}
	if bank.ValueDate != "" {
		date = bank.ValueDate
	}
	if sig.Date != date {
		return
	}
	if v, ok := gridStrain(sig); ok {
		bank.Strain = v
	}
}

func gridStrain(sig *health.DaySignals) (int, bool) {
	switch {
	case sig.LoadPct != nil:
		return int(roundHalfAway(*sig.LoadPct)), true
	case sig.LoadF4 != nil:
		return *sig.LoadF4, true
	}
	return 0, false
}

