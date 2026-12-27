package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
)

// sleepBalanceDirtySettingKey stores the durable obligation to recompute the
// sleep duration balance after a period replacement. It lives in the existing
// tenant settings table (no schema change) and is written in the same
// transaction as the period, so a crash between the period commit and the
// balance recomputation cannot lose the work: the next drain picks it up.
const sleepBalanceDirtySettingKey = "_sleep_balance_dirty_v1"

const sleepBalanceDirtyVersion = 1

// ErrInvalidSleepPeriodSnapshot marks a deterministic rejection of a period
// package: retrying the same receipt can never succeed. Transient database
// errors are returned unwrapped.
var ErrInvalidSleepPeriodSnapshot = errors.New("invalid sleep period snapshot")

type sleepBalanceDirtyState struct {
	Version    int               `json:"version"`
	Generation uint64            `json:"generation"`
	Dirty      map[string]uint64 `json:"dirty"`
}

func lockSleepBalanceDirty(ctx context.Context, tx pgx.Tx) (sleepBalanceDirtyState, error) {
	initial, err := json.Marshal(sleepBalanceDirtyState{Version: sleepBalanceDirtyVersion, Dirty: map[string]uint64{}})
	if err != nil {
		return sleepBalanceDirtyState{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, NOW()::TEXT)
		ON CONFLICT (key) DO NOTHING`, sleepBalanceDirtySettingKey, string(initial)); err != nil {
		return sleepBalanceDirtyState{}, fmt.Errorf("initialize sleep balance journal: %w", err)
	}
	var raw string
	if err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1 FOR UPDATE`, sleepBalanceDirtySettingKey).Scan(&raw); err != nil {
		return sleepBalanceDirtyState{}, fmt.Errorf("lock sleep balance journal: %w", err)
	}
	var state sleepBalanceDirtyState
	if err := json.Unmarshal([]byte(raw), &state); err != nil || state.Version != sleepBalanceDirtyVersion {
		return sleepBalanceDirtyState{}, fmt.Errorf("decode sleep balance journal: %v", err)
	}
	if state.Dirty == nil {
		state.Dirty = map[string]uint64{}
	}
	return state, nil
}

// readSleepBalanceGeneration reads the period-change generation without a
// lock, in the caller's snapshot. A missing journal is generation 0, the
// value lockSleepBalanceDirty initializes it with.
func readSleepBalanceGeneration(ctx context.Context, tx pgx.Tx) (uint64, error) {
	var raw string
	err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1`, sleepBalanceDirtySettingKey).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var state sleepBalanceDirtyState
	if err := json.Unmarshal([]byte(raw), &state); err != nil || state.Version != sleepBalanceDirtyVersion {
		return 0, fmt.Errorf("decode sleep balance journal: %v", err)
	}
	return state.Generation, nil
}

func saveSleepBalanceDirty(ctx context.Context, tx pgx.Tx, state sleepBalanceDirtyState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE settings SET value = $2, updated_at = NOW()::TEXT WHERE key = $1`, sleepBalanceDirtySettingKey, string(raw))
	return err
}

// markSleepBalanceDirtyTx records, in the caller's period transaction, that
// the balance output window starting at wakeDate must be recomputed.
func markSleepBalanceDirtyTx(ctx context.Context, tx pgx.Tx, wakeDate string) error {
	state, err := lockSleepBalanceDirty(ctx, tx)
	if err != nil {
		return err
	}
	state.Generation++
	state.Dirty[wakeDate] = state.Generation
	return saveSleepBalanceDirty(ctx, tx, state)
}

// markOwnNightBalanceDirty records the balance periods a corrected date reaches
// where the period is the night itself (withFinishedNights): the date, and the one after
// it, whose night began that evening. A period the phone closed marks its own change, and
// without a saved balance in reach there is nothing to repair.
func (s *DB) markOwnNightBalanceDirty(ctx context.Context, date string) error {
	tx, ok := s.pool.(*cacheTransaction)
	if !ok {
		return nil
	}
	for _, day := range []string{date, addDaysText(date, 1)} {
		var own bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM sleep_duration_balance_snapshot WHERE wake_date BETWEEN $1 AND $2)
			AND NOT EXISTS (SELECT FROM sleep_period_coverage WHERE wake_date = $1)`, day, addDaysText(day, 13)).Scan(&own); err != nil {
			return err
		}
		if own {
			if err := markSleepBalanceDirtyTx(ctx, tx.Tx, day); err != nil {
				return err
			}
		}
	}
	return nil
}

// markSleepBalanceDirtyFromTx records that every balance output window from
// from through through must be recomputed: a sleep goal change reaches every
// snapshot from its effective date on. One entry per window length covers
// the range; the drain also recomputes the snapshots saved inside it.
func markSleepBalanceDirtyFromTx(ctx context.Context, tx pgx.Tx, from, through string) error {
	if IsBeforeEarliestPlausibleHealthDate(from) {
		from = EarliestPlausibleHealthDate
	}
	start, err := time.Parse("2006-01-02", from)
	if err != nil {
		return err
	}
	end, err := time.Parse("2006-01-02", through)
	if err != nil {
		return err
	}
	state, err := lockSleepBalanceDirty(ctx, tx)
	if err != nil {
		return err
	}
	state.Generation++
	for day := start; !day.After(end); day = day.AddDate(0, 0, health.SleepDurationBalanceWindowDays) {
		state.Dirty[day.Format("2006-01-02")] = state.Generation
	}
	return saveSleepBalanceDirty(ctx, tx, state)
}

func (s *DB) captureSleepBalanceDirty(ctx context.Context) (map[string]uint64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var raw string
	err = tx.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1`, sleepBalanceDirtySettingKey).Scan(&raw)
	if err == pgx.ErrNoRows {
		return nil, tx.Commit(ctx)
	}
	if err != nil {
		return nil, err
	}
	var state sleepBalanceDirtyState
	if err := json.Unmarshal([]byte(raw), &state); err != nil || state.Version != sleepBalanceDirtyVersion {
		return nil, fmt.Errorf("decode sleep balance journal: %v", err)
	}
	return state.Dirty, tx.Commit(ctx)
}

func (s *DB) completeSleepBalanceDirty(ctx context.Context, captured map[string]uint64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	state, err := lockSleepBalanceDirty(ctx, tx)
	if err != nil {
		return err
	}
	changed := false
	for date, generation := range captured {
		if state.Dirty[date] == generation {
			delete(state.Dirty, date)
			changed = true
		}
	}
	if changed {
		if err := saveSleepBalanceDirty(ctx, tx, state); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// PendingSleepBalanceDirtyDates reports how many changed periods still owe a
// balance recomputation (admin status).
func (s *DB) PendingSleepBalanceDirtyDates(ctx context.Context) (int, error) {
	captured, err := s.captureSleepBalanceDirty(ctx)
	return len(captured), err
}

// SleepBalanceOutputWindows returns the union of the balance output dates
// affected by the changed periods: [D, min(D+13, through)] for every D. A
// snapshot for date X reads exactly the fourteen periods X-13..X (goals and
// coverage by period_day, episodes clipped to those periods), so a change of
// period D can only alter snapshots D..D+13. Dates after through are never
// fabricated.
func SleepBalanceOutputWindows(changed []string, through string) []string {
	if through == "" {
		return nil
	}
	end, err := time.Parse("2006-01-02", through)
	if err != nil {
		return nil
	}
	set := map[string]struct{}{}
	for _, raw := range changed {
		start, err := time.Parse("2006-01-02", raw)
		if err != nil || IsBeforeEarliestPlausibleHealthDate(raw) {
			continue
		}
		for offset := 0; offset < health.SleepDurationBalanceWindowDays; offset++ {
			day := start.AddDate(0, 0, offset)
			if day.After(end) {
				break
			}
			set[day.Format("2006-01-02")] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for date := range set {
		out = append(out, date)
	}
	sort.Strings(out)
	return out
}

// ReconcileDirtySleepBalances drains the durable balance journal: it
// recomputes the union of the affected output windows once and then clears
// only the generations it captured, so a period committed meanwhile keeps its
// obligation for the next drain. It returns the number of recomputed dates.
func (s *DB) ReconcileDirtySleepBalances(ctx context.Context, now time.Time) (int, error) {
	captured, err := s.captureSleepBalanceDirty(ctx)
	if err != nil || len(captured) == 0 {
		return 0, err
	}
	changed := make([]string, 0, len(captured))
	for date := range captured {
		changed = append(changed, date)
	}
	// The balance is computed on the tenant zone; a failed zone read keeps
	// the obligation instead of writing snapshots on a fallback zone.
	if _, err := s.reportTZLocationStrict(ctx); err != nil {
		return 0, err
	}
	through, err := s.LatestSleepPeriodCoverageDate(ctx)
	if err != nil {
		return 0, err
	}
	dates := SleepBalanceOutputWindows(changed, strings.TrimSpace(through))
	// A snapshot already saved inside [D, D+13] after the latest covered
	// period (for example today's, saved by a reader) reads the changed
	// period too; recompute it so no stale snapshot outlives the obligation.
	saved, err := s.savedSleepBalanceDates(ctx, SleepBalanceOutputWindows(changed, "9999-12-31"))
	if err != nil {
		return 0, err
	}
	dates = mergeSortedDates(dates, saved)
	for _, date := range dates {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if _, err := s.ReconcileSleepDurationBalance(ctx, date, now); err != nil {
			return 0, fmt.Errorf("reconcile sleep duration balance %s: %w", date, err)
		}
	}
	if err := s.completeSleepBalanceDirty(ctx, captured); err != nil {
		return 0, err
	}
	return len(dates), nil
}

func (s *DB) savedSleepBalanceDates(ctx context.Context, candidates []string) ([]string, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT wake_date FROM sleep_duration_balance_snapshot WHERE wake_date = ANY($1) ORDER BY wake_date`, candidates)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var date string
		if err := rows.Scan(&date); err != nil {
			return nil, err
		}
		out = append(out, date)
	}
	return out, rows.Err()
}

func mergeSortedDates(a, b []string) []string {
	set := make(map[string]struct{}, len(a)+len(b))
	for _, date := range a {
		set[date] = struct{}{}
	}
	for _, date := range b {
		set[date] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for date := range set {
		out = append(out, date)
	}
	sort.Strings(out)
	return out
}

// ValidateSleepPeriodSnapshots runs the deterministic checks that the period
// write applies, without writing, and returns the rejection of each rejected
// wake date. It lets the ingest response report a rejected package at once.
// Implausible (pre-cutoff) dates are skipped by the writer and are therefore
// not rejections here. A failed timezone read returns an error and no
// verdict: the validation cannot run, which is not a rejection.
func (s *DB) ValidateSleepPeriodSnapshots(ctx context.Context, coverage []SleepPeriodCoverageCommitment, episodes map[string][]CompletedSleepEpisodeCommitment) (map[string]error, error) {
	if len(coverage) == 0 {
		return nil, nil
	}
	loc, err := s.reportTZLocationStrict(ctx)
	if err != nil {
		return nil, err
	}
	rejected := map[string]error{}
	for _, period := range coverage {
		if IsBeforeEarliestPlausibleHealthDate(period.WakeDate) {
			continue
		}
		if err := validateSleepPeriodCoverageCommitment(period, loc); err != nil {
			rejected[period.WakeDate] = fmt.Errorf("%w: %v", ErrInvalidSleepPeriodSnapshot, err)
			continue
		}
		if err := validateCompletedSleepEpisodeCommitments(period, episodes[period.WakeDate]); err != nil {
			rejected[period.WakeDate] = fmt.Errorf("%w: %v", ErrInvalidSleepPeriodSnapshot, err)
		}
	}
	return rejected, nil
}
