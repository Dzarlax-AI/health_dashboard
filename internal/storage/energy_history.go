package storage

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"health-receiver/internal/health"
)

// EnergyHistoryPoint is one legacy day-level EnergyBank point from
// daily_scores.energy_*. The v2 hourly chart reads energy_snapshots instead;
// these rows stay as a compatibility history/verdict source for old data.
type EnergyHistoryPoint struct {
	Date       string `json:"date"`
	Capacity   int    `json:"capacity"`
	CurrentEOD int    `json:"current_eod"`
	Drain      int    `json:"drain"`
	Verdict    string `json:"verdict"`
}

// SaveEnergyBankSnapshot upserts a legacy EOD EnergyBank snapshot into
// daily_scores.energy_*. It returns write errors to the mutation coordinator;
// briefing rendering itself remains independent from this compatibility write.
//
// Called only from the derived-state refresh coordinator. By construction the
// previous day's row freezes once today rolls over (no more recompute for
// it from a read path). Backfilling historical rows is intentionally out of
// scope — adding that prematurely would lock in numbers from an evolving
// formula. Track via Todoist: 6gX922PFjx82PvGf.
func (s *DB) SaveEnergyBankSnapshot(date string, eb *health.EnergyBank) error {
	if eb == nil || date == "" {
		return nil
	}
	ctx, cancel := queryCtx()
	defer cancel()
	_, err := s.execBriefingWrite(ctx, `
		INSERT INTO daily_scores (date, energy_capacity, energy_eod_current, energy_drain, energy_verdict, computed_at)
		VALUES ($1, $2, $3, $4, $5, NOW()::text)
		ON CONFLICT(date) DO UPDATE SET
			energy_capacity    = excluded.energy_capacity,
			energy_eod_current = excluded.energy_eod_current,
			energy_drain       = excluded.energy_drain,
			energy_verdict     = excluded.energy_verdict,
			computed_at        = excluded.computed_at`,
		date, eb.Capacity, eb.Current, eb.DrainSoFar, eb.ActionVerdict)
	return err
}

// RefreshLegacyEnergyBankSnapshot keeps the compatibility day-level history
// in sync from the canonical briefing, but deliberately does so only from a
// mutation-driven coordinator. GetHealthBriefing itself stays read-only.
func (s *DB) RefreshLegacyEnergyBankSnapshot(lang string) error {
	briefing, handled, err := s.sleepRolloutBriefing(lang, true)
	if !handled && err == nil {
		briefing, err = s.getHealthBriefing(lang, nil, nil)
	}
	if err != nil {
		return fmt.Errorf("get health briefing: %w", err)
	}
	if briefing == nil || briefing.EnergyBank == nil || briefing.Date == "" {
		return nil
	}
	return s.SaveEnergyBankSnapshot(briefing.Date, briefing.EnergyBank)
}

// EnergyHistoryDay is one legacy day-level EnergyBank row with every stored
// value nullable: a value the row does not carry stays nil, never 0.
type EnergyHistoryDay struct {
	Date       string `json:"date"`
	Capacity   *int   `json:"capacity"`
	CurrentEOD *int   `json:"current_eod"`
	Drain      *int   `json:"drain"`
	Verdict    string `json:"verdict"`
}

const energyHistorySelect = `
		SELECT date, energy_capacity, energy_eod_current, energy_drain, energy_verdict
		FROM daily_scores
		WHERE energy_verdict IS NOT NULL`

func scanEnergyHistoryDays(rows pgx.Rows) ([]EnergyHistoryDay, error) {
	defer rows.Close()
	var out []EnergyHistoryDay
	for rows.Next() {
		var p EnergyHistoryDay
		var verdict *string
		if err := rows.Scan(&p.Date, &p.Capacity, &p.CurrentEOD, &p.Drain, &verdict); err != nil {
			return nil, fmt.Errorf("scan energy history row: %w", err)
		}
		if verdict != nil {
			p.Verdict = *verdict
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetEnergyHistory returns the most recent `days` legacy EOD snapshots in
// ascending date order. Rows without an energy_verdict are skipped. Current
// dashboard hourly history should use GetEnergyHistoryV2; this path remains
// for day-level compatibility and AI verdict-history context.
//
// This is the row-count mode: the last N qualifying rows, which can span more
// than N calendar days when the history has gaps, and a NULL stored value is
// served as 0 (the released /api/energy-history serialization). Screens that
// need a calendar window and a missing value use EnergyHistoryCalendar.
func (s *DB) GetEnergyHistory(days int) ([]EnergyHistoryPoint, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.EnergyHistoryRows(ctx, days)
}

// EnergyHistoryRows is the row-count mode of the energy history (see
// GetEnergyHistory): exactly the released selection and serialization.
func (s *DB) EnergyHistoryRows(ctx context.Context, days int) ([]EnergyHistoryPoint, error) {
	if days <= 0 {
		days = 14
	}
	if days > 365 {
		days = 365
	}
	rows, err := s.pool.Query(ctx, energyHistorySelect+`
		ORDER BY date DESC
		LIMIT $1`, days)
	if err != nil {
		return nil, err
	}
	nullable, err := scanEnergyHistoryDays(rows)
	if err != nil {
		return nil, err
	}
	var out []EnergyHistoryPoint
	for _, d := range nullable {
		p := EnergyHistoryPoint{Date: d.Date, Verdict: d.Verdict}
		if d.Capacity != nil {
			p.Capacity = *d.Capacity
		}
		if d.CurrentEOD != nil {
			p.CurrentEOD = *d.CurrentEOD
		}
		if d.Drain != nil {
			p.Drain = *d.Drain
		}
		out = append(out, p)
	}
	// Reverse to ascending order.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// EnergyHistoryCalendar is the calendar-window mode: the qualifying rows whose
// date lies in from..to (inclusive, tenant-local YYYY-MM-DD), in ascending date
// order. A day without a row is absent, and a stored NULL stays nil; a genuine
// zero stays 0. No value is ever invented for a missing one.
func (s *DB) EnergyHistoryCalendar(ctx context.Context, from, to string) ([]EnergyHistoryDay, error) {
	rows, err := s.pool.Query(ctx, energyHistorySelect+`
		  AND SUBSTRING(date, 1, 10) >= $1 AND SUBSTRING(date, 1, 10) <= $2
		ORDER BY date ASC`, from, to)
	if err != nil {
		return nil, err
	}
	return scanEnergyHistoryDays(rows)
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
