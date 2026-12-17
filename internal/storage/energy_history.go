package storage

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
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
// one. A past day is judged on the grid (GridEnergyVerdictSQL: its morning
// capacity and the grid bands, without live illness inputs, which past days do
// not keep). Today keeps the verdict the briefing wrote to daily_scores, which
// is the same grid verdict with today's safety caps applied.
func (s *DB) energyHistoryVerdicts(ctx context.Context, from, to string) (map[string]string, error) {
	today := s.TodayContext(ctx)
	out := map[string]string{}
	if _, err := s.RefreshIllnessDays(ctx, from, to, illnessDailyReadLimit); err != nil {
		// Without a stored signal a past day is judged without the illness cap.
		log.Printf("[GRID] illness days %s..%s: %v", from, to, err)
	}
	rows, err := s.pool.Query(ctx, `select date, verdict from (`+dbtmetrics.GridEnergyVerdictSQL(
		`(select date, local_hour, energy_bank, energy_drain, flags from grid_hourly_composites
		   where date between (($1::date) - 181)::text and $2::text)`,
		`(select g.date, null::text[] as flags, i.confidence, i.pattern
		    from grid_daily_composites g left join grid_daily_illness i using (date)
		   where g.date between $1 and $2 and g.date < $3)`)+`) v`, from, to, today)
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
	if today >= from && today <= to {
		var v *string
		err := s.pool.QueryRow(ctx, `select energy_verdict from daily_scores where substring(date,1,10) = $1`, today).Scan(&v)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if v != nil && *v != "" {
			out[today] = *v
		}
	}
	return out, nil
}
