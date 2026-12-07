package storage

import (
	"context"
	"fmt"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// energyDisplayQuery runs the energy_display_v1 macro over one snapshot row.
// The macro owns clamping, drain floor, capacity, morning level, band and fill.
var energyDisplayQuery = `with input as (select $1::int as bank, $2::int as drain_delta, $3::bool as stale),
energy_display as (` + dbtmetrics.EnergyDisplaySQL("input") + `)
select status, display, drain, capacity, morning_level, band, fill_pct from energy_display`

// energyDisplay is the macro result for one snapshot. Numeric fields are nil
// unless Status is "ok".
type energyDisplay struct {
	Status       string
	Display      *int
	Drain        *int
	Capacity     *int
	MorningLevel *int
	Band         *string
	FillPct      *int
}

func (s *DB) evaluateEnergyDisplay(ctx context.Context, bank, drainDelta int, stale bool) (energyDisplay, error) {
	var d energyDisplay
	err := s.pool.QueryRow(ctx, energyDisplayQuery, bank, drainDelta, stale).Scan(
		&d.Status, &d.Display, &d.Drain, &d.Capacity, &d.MorningLevel, &d.Band, &d.FillPct)
	if err != nil {
		return energyDisplay{}, fmt.Errorf("energy display macro: %w", err)
	}
	return d, nil
}

// energySnapshotDisplay runs the display macro for a stored, non-stale snapshot.
// The returned Display, Drain and Capacity are always set.
func (s *DB) energySnapshotDisplay(snap *LatestEnergySnapshot) (energyDisplay, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	d, err := s.evaluateEnergyDisplay(ctx, snap.Bank, snap.DrainDelta, false)
	if err != nil {
		return energyDisplay{}, err
	}
	if d.Status != "ok" || d.Display == nil || d.Drain == nil || d.Capacity == nil {
		return energyDisplay{}, fmt.Errorf("energy display macro returned status %q for a live snapshot", d.Status)
	}
	return d, nil
}
