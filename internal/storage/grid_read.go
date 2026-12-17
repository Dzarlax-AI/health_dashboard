package storage

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"health-receiver/internal/health"
)

// Read side of the unified grid (phase 4). Read-only: no formulas live here,
// Go only picks rows and assembles. A day without a value is absent (or nil),
// never 0 and never an average.

// GridEnergyDay is one day of the energy history, all numbers from the grid.
type GridEnergyDay struct {
	Date string
	// EOD is the end-of-day bank: energy_eod of a past day, the bank of the
	// latest completed hour for today.
	EOD int
	// Capacity is the morning bank before the day's drain: bank + cumulative
	// drain of the first hour of the date that is not sleep_pending (the end of
	// that hour already holds up to an hour of drain), clamped to 0..100. The
	// grid verdict judges the same value (grid_energy_verdict_v1). nil if there
	// is none.
	Capacity *int
	// Drain is the day's drain up to the EOD hour. energy_drain of an hourly
	// row is CUMULATIVE for the day, not per hour: gridEnergyHoursSQL feeds
	// EnergyBankDrainSQL the running active-kcal sum of the day (so_far), and
	// the bank of the hour is EnergyBankStepSQL(incoming, quality, drain). So
	// the day's drain is the value at the EOD hour, not a sum of hours.
	// nil if that row has no value.
	Drain *int
	// AsOfHour and Partial are set for today only (latest completed hour).
	AsOfHour *int
	Partial  bool
}

// GridEnergyHour is one grid hour with a bank.
type GridEnergyHour struct {
	Date      string
	LocalHour int
	HourUTC   time.Time
	Bank      int
	Flags     []string
}

type gridEnergyRow struct {
	date  string
	hour  int
	bank  int
	drain *float64
	flags []string
}

// GridEnergyDays returns one entry per date of from..to that has an energy
// value, ascending.
func (s *DB) GridEnergyDays(ctx context.Context, from, to string) ([]GridEnergyDay, error) {
	today := s.TodayContext(ctx)

	eod := map[string]int{}
	rows, err := s.pool.Query(ctx, `select date, energy_eod::int from grid_daily_composites
		where date between $1 and $2 and energy_eod is not null`, from, to)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var d string
		var v int
		if err := rows.Scan(&d, &v); err != nil {
			rows.Close()
			return nil, err
		}
		eod[d] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	hourly, err := s.gridEnergyRows(ctx, from, to)
	if err != nil {
		return nil, err
	}
	byDate := map[string][]gridEnergyRow{}
	var dates []string
	for _, r := range hourly {
		if _, ok := byDate[r.date]; !ok {
			dates = append(dates, r.date)
		}
		byDate[r.date] = append(byDate[r.date], r)
	}

	set := map[string]bool{}
	for d := range eod {
		if d != today {
			set[d] = true
		}
	}
	// Today counts only with a measured hour: before wake the bank holds
	// yesterday's value (sleep_pending), a held night or a stale bank is not
	// a measurement either.
	var todayLast *gridEnergyRow
	if today >= from && today <= to {
		for i := len(byDate[today]) - 1; i >= 0; i-- {
			if r := byDate[today][i]; !GridEnergyHeld(r.flags) && !slices.Contains(r.flags, "sleep_pending") {
				todayLast = &byDate[today][i]
				break
			}
		}
		if todayLast != nil {
			set[today] = true
		}
	}
	out := make([]GridEnergyDay, 0, len(set))
	for d := range set {
		hs := byDate[d]
		day := GridEnergyDay{Date: d}
		last := (*gridEnergyRow)(nil)
		if d == today {
			last = todayLast
			day.EOD = last.bank
			h := last.hour
			day.AsOfHour = &h
			day.Partial = true
		} else {
			day.EOD = eod[d]
			if len(hs) > 0 {
				last = &hs[len(hs)-1]
			}
		}
		for _, r := range hs {
			if !slices.Contains(r.flags, "sleep_pending") {
				// Same rule as grid_energy_verdict_v1: a held night or a
				// stale bank gives no morning capacity.
				if GridEnergyHeld(r.flags) {
					break
				}
				m := float64(r.bank)
				if r.drain != nil {
					m += *r.drain
				}
				v := int(roundHalfAway(max(0, min(100, m))))
				day.Capacity = &v
				break
			}
		}
		if last != nil && last.drain != nil {
			v := int(roundHalfAway(*last.drain))
			day.Drain = &v
		}
		out = append(out, day)
	}
	slices.SortFunc(out, func(a, b GridEnergyDay) int { return strings.Compare(a.Date, b.Date) })
	return out, nil
}

// GridEnergyHeld reports a grid energy hour that is not a measurement: the
// night was held (missing_sleep_input) or the bank is stale.
func GridEnergyHeld(flags []string) bool {
	return slices.Contains(flags, "missing_sleep_input") || slices.Contains(flags, "energy_stale")
}

// GridEnergyPlottable reports a grid hour the energy timeline may draw: the
// same exclusions as the live point (and the former snapshot timeline).
func GridEnergyPlottable(flags []string) bool {
	return !GridEnergyHeld(flags) && !slices.Contains(flags, "backfilled") && !slices.Contains(flags, "activity_pending")
}

func roundHalfAway(v float64) float64 {
	if v < 0 {
		return -float64(int(-v + 0.5))
	}
	return float64(int(v + 0.5))
}

// gridEnergyRows reads hours with a bank, ordered by date and hour.
func (s *DB) gridEnergyRows(ctx context.Context, from, to string) ([]gridEnergyRow, error) {
	rows, err := s.pool.Query(ctx, `select date, local_hour::int, energy_bank::int, energy_drain::float8, coalesce(flags,'{}')
		from grid_hourly_composites where date between $1 and $2 and energy_bank is not null
		order by date, local_hour`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []gridEnergyRow
	for rows.Next() {
		var r gridEnergyRow
		if err := rows.Scan(&r.date, &r.hour, &r.bank, &r.drain, &r.flags); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GridEnergyHours returns the grid hours of from..to that have a bank, ordered
// by hour_utc.
func (s *DB) GridEnergyHours(ctx context.Context, from, to string) ([]GridEnergyHour, error) {
	rows, err := s.pool.Query(ctx, `select date, local_hour::int, hour_utc, energy_bank::int, coalesce(flags,'{}')
		from grid_hourly_composites where date between $1 and $2 and energy_bank is not null
		order by hour_utc, date, local_hour`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GridEnergyHour
	for rows.Next() {
		var h GridEnergyHour
		if err := rows.Scan(&h.Date, &h.LocalHour, &h.HourUTC, &h.Bank, &h.Flags); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// Day stress states of DaySignals.StressState.
const (
	StressStateIndex        = "index"
	StressStatePreliminary  = "preliminary"
	StressStateAccruing     = "accruing"
	StressStateColdBaseline = "cold_baseline"
	StressStateInsufficient = "insufficient"
	StressStateMissingSteps = "missing_steps"
	// StressStateNone: the day has load but no day-stress data at all.
	StressStateNone = "none"
)

// gridStressMinRestHours is the phase 3 rule: no index below 4 rest hours
// (grid_day_stress_v1).
const gridStressMinRestHours = 4

// gridStressState picks the one state of a day. Precedence, first match wins:
//  1. index: a day-stress number exists and rest hours >= 4;
//  2. cold_baseline: flag stress_cold_baseline (nothing to compare with);
//  3. missing_steps: flag stress_missing_steps (no index, by 1);
//  4. today (partial): 1..3 rest hours -> preliminary, else accruing;
//  5. past day: insufficient (flag stress_insufficient_rest_hours or fewer
//     than 4 rest hours).
//
// A day with no stress data at all is "none" (set by the callers).
//
// The caller has already cleared the number for "preliminary".
func gridStressState(today bool, dayStress *float64, rest *int, flags []string) string {
	n := 0
	if rest != nil {
		n = *rest
	}
	switch {
	case dayStress != nil && n >= gridStressMinRestHours:
		return StressStateIndex
	case slices.Contains(flags, "stress_cold_baseline"):
		return StressStateColdBaseline
	case slices.Contains(flags, "stress_missing_steps"):
		return StressStateMissingSteps
	case today && n >= 1 && n < gridStressMinRestHours:
		return StressStatePreliminary
	case today && n == 0:
		return StressStateAccruing
	default:
		return StressStateInsufficient
	}
}

// finishStressState keeps the number and the elevated mark only for an index
// day: a day without a valid index shows neither (no alarm without data).
func finishStressState(sig *health.DaySignals, flags []string) {
	if sig.StressState != StressStateIndex {
		sig.DayStress = nil
		sig.StressElevated = false
		return
	}
	sig.StressElevated = slices.Contains(flags, "stress_elevated")
}

func stressFlagsOf(flags []string) []string {
	var out []string
	for _, f := range flags {
		if strings.HasPrefix(f, "stress_") && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// GridDaySignals is the one assembler of load and day stress per date, shared
// by the energy screen and the briefing/AI facts. Past days come from
// grid_daily_composites; today from the latest completed hour of
// grid_hourly_composites (as_of_hour, partial). A date with neither load nor
// stress data is absent.
func (s *DB) GridDaySignals(ctx context.Context, from, to string) ([]health.DaySignals, error) {
	today := s.TodayContext(ctx)
	daily := map[string]*health.DaySignals{}
	dailyFlags := map[string][]string{}
	var dates []string

	rows, err := s.pool.Query(ctx, `select date, load_pct::float8, load_f4::int, day_stress::float8, rest_hours::int,
		coalesce(flags,'{}') from grid_daily_composites where date between $1 and $2 order by date`, from, to)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var d health.DaySignals
		var flags []string
		if err := rows.Scan(&d.Date, &d.LoadPct, &d.LoadF4, &d.DayStress, &d.RestHours, &flags); err != nil {
			rows.Close()
			return nil, err
		}
		daily[d.Date] = &d
		dailyFlags[d.Date] = flags
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := []health.DaySignals{}
	for d := range daily {
		if d != today {
			dates = append(dates, d)
		}
	}
	slices.Sort(dates)
	for _, d := range dates {
		sig := daily[d]
		flags := dailyFlags[d]
		sf := stressFlagsOf(flags)
		hasStress := sig.DayStress != nil || sig.RestHours != nil || len(sf) > 0
		if sig.LoadPct == nil && sig.LoadF4 == nil && !hasStress {
			continue
		}
		sig.StressFlags = sf
		sig.StressState = gridStressState(false, sig.DayStress, sig.RestHours, flags)
		if !hasStress {
			sig.StressState = StressStateNone
		}
		finishStressState(sig, flags)
		out = append(out, *sig)
	}

	if today >= from && today <= to {
		t, err := s.gridTodaySignals(ctx, today, dailyFlags[today])
		if err != nil {
			return nil, err
		}
		if t != nil {
			out = append(out, *t)
		}
	}
	return out, nil
}

// gridTodaySignals assembles today from the latest completed hour row.
func (s *DB) gridTodaySignals(ctx context.Context, today string, dailyFlags []string) (*health.DaySignals, error) {
	sig := health.DaySignals{Date: today, Partial: true}
	var flags []string
	var hour, restN, restKnown int
	err := s.pool.QueryRow(ctx, `select l.local_hour::int, l.load_pct::float8, l.load_f4::int, l.day_stress_so_far::float8,
		coalesce(l.flags,'{}'),
		(select count(*) filter (where rest_hour)::int from grid_hourly_composites where date = $1),
		(select count(rest_hour)::int from grid_hourly_composites where date = $1)
		from grid_hourly_composites l where l.date = $1 order by l.local_hour desc limit 1`, today).
		Scan(&hour, &sig.LoadPct, &sig.LoadF4, &sig.DayStress, &flags, &restN, &restKnown)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	sig.AsOfHour = &hour
	if restKnown > 0 {
		sig.RestHours = &restN
	}
	all := append(slices.Clone(flags), dailyFlags...)
	sf := stressFlagsOf(all)
	hasStress := sig.DayStress != nil || sig.RestHours != nil || len(sf) > 0
	if sig.LoadPct == nil && sig.LoadF4 == nil && !hasStress {
		return nil, nil
	}
	if restN < gridStressMinRestHours {
		sig.DayStress = nil // no number before 4 rest hours
	}
	sig.StressFlags = sf
	sig.StressState = gridStressState(true, sig.DayStress, sig.RestHours, all)
	if !hasStress {
		sig.StressState = StressStateNone
	}
	finishStressState(&sig, all)
	return &sig, nil
}

// GridLatestDaySignals returns today's signals if any, else the latest past
// day with any value (with its date), else nil.
func (s *DB) GridLatestDaySignals(ctx context.Context) (*health.DaySignals, error) {
	today := s.TodayContext(ctx)
	if t, err := s.GridDaySignals(ctx, today, today); err != nil {
		return nil, err
	} else if len(t) > 0 {
		return &t[0], nil
	}
	// Past days: walk back until a day passes the same filters as GridDaySignals.
	rows, err := s.pool.Query(ctx, `select date from grid_daily_composites where date < $1
		and (load_pct is not null or load_f4 is not null or day_stress is not null or rest_hours is not null
		     or exists (select 1 from unnest(flags) f where f like 'stress\_%'))
		order by date desc limit 30`, today)
	if err != nil {
		return nil, err
	}
	var cand []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			return nil, err
		}
		cand = append(cand, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, d := range cand {
		r, err := s.GridDaySignals(ctx, d, d)
		if err != nil {
			return nil, err
		}
		if len(r) > 0 {
			return &r[0], nil
		}
	}
	return nil, nil
}
