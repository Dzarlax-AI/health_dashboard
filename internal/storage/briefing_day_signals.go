package storage

import (
	"context"
	"errors"
	"log"

	"github.com/jackc/pgx/v5"
	dbtmetrics "health-receiver/experiments/dbt_metrics"

	"health-receiver/internal/health"
)

// attachBriefingDaySignals adds the unified grid day (phase 4) to the briefing
// and makes EnergyBank.Strain show the grid load and EnergyBank.Stress the grid
// night stress (owner decision 17.12: Stress stays the night value), so the
// briefing, MCP and the released clients never see two values of either.
//
// It runs after every computation of the briefing; none of them reads the
// strain or stress (grid rule 6 retired the formula 4 bank that set them).
//
// A failed grid read leaves the briefing without day_signals and the strain
// or stress not yet read at 0 (energyBankBase).
func (s *DB) attachBriefingDaySignals(ctx context.Context, resp *health.BriefingResponse) {
	sig, err := s.GridLatestDaySignals(ctx)
	if err != nil {
		log.Printf("[GRID] briefing day signals: %v", err)
		return
	}
	resp.DaySignals = sig
	s.applyGridBankDay(ctx, resp.EnergyBank, resp.Date)
}

// applyGridBankDay fills the bank's strain and stress from the stored grid
// rows of the bank's day: the day load (for today the load of the latest
// measured hour, which grid_daily_composites keeps while later hours are
// still accruing without a load) and the night stress. The two reads are
// independent; a failed read leaves its field as it was.
func (s *DB) applyGridBankDay(ctx context.Context, bank *health.EnergyBank, date string) {
	if bank == nil {
		return
	}
	if bank.ValueDate != "" {
		date = bank.ValueDate
	}
	if load, err := s.gridDayLoad(ctx, date); err != nil {
		log.Printf("[GRID] briefing day load: %v", err)
	} else {
		applyGridBankSignals(bank, date, load)
	}
	if v, err := s.GridNightStress(ctx, date); err != nil {
		log.Printf("[GRID] briefing night stress: %v", err)
	} else if v != nil {
		bank.Stress = *v
	}
}

// gridDayLoad is the stored activity load of one date (grid_daily_composites),
// as day signals with only the load set; nil when the grid has no row.
func (s *DB) gridDayLoad(ctx context.Context, date string) (*health.DaySignals, error) {
	sig := health.DaySignals{Date: date}
	err := s.pool.QueryRow(ctx, `select load_pct::float8, load_f4::int from grid_daily_composites where date = $1`, date).
		Scan(&sig.LoadPct, &sig.LoadF4)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sig, nil
}

// GridNightStress is the night autonomic stress of the wake date on the grid
// (GridNightStressSQL over grid_daily_composites), nil when the grid has no
// night z for that date.
func (s *DB) GridNightStress(ctx context.Context, date string) (*int, error) {
	var v *int
	err := s.pool.QueryRow(ctx, `select night_stress from (`+dbtmetrics.GridNightStressSQL(
		`(select date, night_hrv_z::float8 as night_hrv_z, night_rhr_z::float8 as night_rhr_z
		    from grid_daily_composites where date = $1)`)+`) n`, date).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return v, err
}

// applyGridBankSignals replaces the presented strain of the bank with the grid
// load of the bank's own day: load_pct rounded (half away from zero), else
// load_f4. Strain is a plain int the released iOS app decodes as required Int,
// so where the grid has no load for that day it stays 0 (energyBankBase).
// Stress (night stress) is set separately from GridNightStress.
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
