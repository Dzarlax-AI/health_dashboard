package storage

import (
	"context"
	"fmt"
	"time"
)

// EnergyHistoryPoint is one day-level EnergyBank point of the released
// /api/energy-history?granularity=day serialization, from the unified grid.
type EnergyHistoryPoint struct {
	Date       string `json:"date"`
	Capacity   int    `json:"capacity"`
	CurrentEOD int    `json:"current_eod"`
	Drain      int    `json:"drain"`
	Verdict    string `json:"verdict"`
}

// EnergyHistoryDay is one day-level EnergyBank row with every stored
// value nullable: a value the row does not carry stays nil, never 0.
type EnergyHistoryDay struct {
	Date       string `json:"date"`
	Capacity   *int   `json:"capacity"`
	CurrentEOD *int   `json:"current_eod"`
	Drain      *int   `json:"drain"`
	Verdict    string `json:"verdict"`
}

// EnergyHistoryCalendar is the calendar-window mode: one entry per date of
// from..to (inclusive, tenant-local YYYY-MM-DD) that has a grid energy value,
// in ascending date order. Numbers come from the unified grid
// (GridEnergyDays): CurrentEOD is the end-of-day bank (for today the bank of
// the latest completed hour), Capacity the morning bank, Drain the day's drain.
// Capacity and Drain stay nil when the grid has none. Verdict: see
// energyHistoryVerdicts; "" when there is none. A day
// without a grid value is absent; no value is ever invented for a missing one.
func (s *DB) EnergyHistoryCalendar(ctx context.Context, from, to string) ([]EnergyHistoryDay, error) {
	days, err := s.GridEnergyDays(ctx, from, to)
	if err != nil {
		return nil, err
	}
	if len(days) == 0 {
		return nil, nil
	}
	verdicts, err := s.energyHistoryVerdicts(ctx, from, to)
	if err != nil {
		return nil, err
	}
	out := make([]EnergyHistoryDay, 0, len(days))
	for _, d := range days {
		eod := d.EOD
		out = append(out, EnergyHistoryDay{Date: d.Date, Capacity: d.Capacity, CurrentEOD: &eod, Drain: d.Drain, Verdict: verdicts[d.Date]})
	}
	return out, nil
}

// EnergyHistoryGridPoints is the released /api/energy-history?granularity=day
// serialization over a calendar window of `days` days ending today. The
// released iOS decodes capacity, current_eod and drain as non-null Int, so a
// day whose grid row lacks Capacity or Drain is omitted: an unknown value is
// never sent as 0. Verdict is "" when daily_scores has none.
func (s *DB) EnergyHistoryGridPoints(ctx context.Context, days int) ([]EnergyHistoryPoint, error) {
	if days <= 0 {
		days = 14
	}
	if days > 365 {
		days = 365
	}
	from, to := s.EnergyHistoryWindowFor(ctx, days)
	cal, err := s.EnergyHistoryCalendar(ctx, from, to)
	if err != nil {
		return nil, err
	}
	out := make([]EnergyHistoryPoint, 0, len(cal))
	for _, d := range cal {
		if d.CurrentEOD == nil || d.Capacity == nil || d.Drain == nil {
			continue
		}
		out = append(out, EnergyHistoryPoint{Date: d.Date, Capacity: *d.Capacity, CurrentEOD: *d.CurrentEOD, Drain: *d.Drain, Verdict: d.Verdict})
	}
	return out, nil
}

// EnergyHistoryWindowFor returns the from..to tenant-local dates of an
// N-day calendar window ending today (inclusive), for EnergyHistoryCalendar.
func (s *DB) EnergyHistoryWindowFor(ctx context.Context, days int) (from, to string) {
	to = s.TodayContext(ctx)
	end, err := time.Parse(time.DateOnly, to)
	if err != nil || days < 1 {
		return to, to
	}
	return end.AddDate(0, 0, -(days - 1)).Format(time.DateOnly), to
}

// energyHistoryVerdicts returns the verdict of every date of from..to that has
// one: the row the grid pass stored (grid_daily_verdict, grid rule 5), today
// included. Today without a stored row (no usable morning yet) keeps the
// verdict the briefing wrote to daily_scores.
func (s *DB) energyHistoryVerdicts(ctx context.Context, from, to string) (map[string]string, error) {
	out := map[string]string{}
	rows, err := s.pool.Query(ctx, `select date, verdict from grid_daily_verdict where date between $1 and $2`, from, to)
	if err != nil {
		return nil, fmt.Errorf("grid energy verdicts: %w", err)
	}
	for rows.Next() {
		var d, v string
		if err := rows.Scan(&d, &v); err != nil {
			rows.Close()
			return nil, err
		}
		out[d] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
