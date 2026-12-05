package storage

import (
	"context"
	"fmt"
	"log"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"health-receiver/internal/health"
)

// RefreshChangedCache keeps large imports from monopolizing the cache gate.
// Ordinary small syncs retain their existing single inline refresh path.
func (s *DB) RefreshChangedCache(ctx context.Context, dates []string) error {
	if len(dates) == 0 {
		return nil
	}
	if len(dates) <= 8 {
		return s.UpsertRecentCache(dates, true)
	}
	sorted := append([]string(nil), dates...)
	sort.Strings(sorted)
	for _, date := range sorted {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.UpsertRecentCache([]string{date}, false); err != nil {
			return err
		}
	}
	return s.RecomputeReadinessSince(sorted[0])
}

// RunCacheMaintenance resumes startup recovery without holding the cache lock
// across the historical range. The caller runs one installation-wide worker.
// finish must synchronously refresh Today and drain durable dirty generations.
func (s *DB) RunCacheMaintenance(ctx context.Context, tz string, finish func([]string) error) error {
	if err := s.reconcileHRVRepairDirty(ctx); err != nil {
		return fmt.Errorf("restore HRV repair obligations: %w", err)
	}
	state, err := s.LoadCacheMaintenance(ctx)
	if err != nil {
		return err
	}
	if state.TargetIdentity != CacheMaintenanceIdentity() && (state.CompletedIdentity != CacheMaintenanceIdentity() || state.TargetIdentity != "") {
		from, to, empty, err := s.CacheMaintenanceDateRange(ctx)
		if err != nil {
			return err
		}
		if empty {
			if len(state.Dirty) == 0 {
				return nil
			}
		} else {
			state, err = s.BeginCacheMaintenance(ctx, from, to)
			if err != nil {
				return err
			}
		}
	}
	if state.TargetIdentity != "" {
		finishRefresh := s.BeginDashboardRefresh()
		defer finishRefresh()
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return err
	}
	var ladder maintenanceLadder // reduced spans after rollbacks and timeouts
	for state.NextDate != "" {
		date := state.NextDate
		if err := s.cacheMu.LockBackground(ctx); err != nil {
			return err
		}
		err = func() error {
			defer s.cacheMu.Unlock()
			// Read protection after acquiring the gate: a foreground mutation
			// may have completed while this background unit was waiting.
			current, err := s.LoadCacheMaintenance(ctx)
			if err != nil {
				return err
			}
			last, unitTimeout := date, 30*time.Second
			if current.Phase != "aggregates" {
				if last, unitTimeout, err = maintenanceUnitEndCapped(current.Phase, date, current.EndDate, ladder.capFor(current.Phase, date)); err != nil {
					return err
				}
			}
			unitCtx, cancel := context.WithTimeout(ctx, unitTimeout)
			defer cancel()
			unitCtx = markMaintenanceUnit(unitCtx)
			err = s.runCacheTransaction(unitCtx, func(unit *DB) error {
				if current.Phase == "aggregates" {
					if current.ForegroundDates[date] || s.cacheAppliedGenerations[date] != 0 {
						return nil
					}
					return unit.rebuildHistoricalAggregateDate(unitCtx, date)
				}
				return unit.runMaintenanceUnit(unitCtx, current.Phase, date, last, tz, loc, current.FromDate, current.EndDate)
			})
			if err != nil {
				// A confirmed rollback leaves the cursor where it was: release the
				// gate and retry the same dates as smaller units, each with its
				// own gate hold, timeout and transaction. Anything else is fatal.
				if smaller := maintenanceSmallerSpan(daysBetween(date, last)); maintenanceRetryable(ctx, unitCtx, err) && smaller > 0 {
					log.Printf("maintenance %s %s..%s rolled back (%v); retrying in units of %d dates", current.Phase, date, last, err, smaller)
					ladder.stepDown(current.Phase, smaller, last)
					return nil
				}
				return fmt.Errorf("maintenance %s %s: %w", current.Phase, date, err)
			}

			next, err := addDay(last)
			if err != nil {
				return err
			}
			previous := state
			state, err = s.AdvanceCacheMaintenance(ctx, next)
			if err != nil {
				return err
			}
			if current.Phase == CacheMaintenancePhaseAggregates && previous.Phase == CacheMaintenancePhaseAggregates && state.Phase != CacheMaintenancePhaseAggregates {
				// Every aggregate unit is done and the gate is still held.
				if _, err := s.absorbAppliedDirty(ctx, state.FromDate, state.EndDate, maintenanceToday(s)); err != nil {
					return fmt.Errorf("absorb applied dirty dates: %w", err)
				}
			}
			return nil
		}()
		if err != nil {
			return err
		}
	}
	state, err = s.LoadCacheMaintenance(ctx)
	if err != nil {
		return err
	}
	if len(state.Dirty) != 0 {
		if finish == nil {
			return fmt.Errorf("cache maintenance needs a dependent-stage callback")
		}
		// Dates this process already handed to the dependent stages at their
		// current generation are in flight (or done): the coordinator owns their
		// retries, so a requeue after a wait timeout must not pend them again.
		if dates := s.undeliveredDirtyDates(state.Dirty); len(dates) != 0 {
			if err := finish(dates); err != nil {
				return err
			}
		}
	}
	if finish != nil {
		if err := finish(nil); err != nil {
			return err
		}
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	state, err = s.LoadCacheMaintenance(ctx)
	if err != nil {
		return err
	}
	if len(state.Dirty) != 0 {
		return fmt.Errorf("cache maintenance received a newer correction before publication")
	}
	if state.TargetIdentity != "" && state.Phase != CacheMaintenancePhaseComplete {
		return fmt.Errorf("cache maintenance phases are incomplete")
	}
	return s.runCacheTransaction(ctx, func(unit *DB) error {
		if err := unit.refreshDashboardSnapshotLocked(ctx); err != nil {
			return err
		}
		if state.TargetIdentity != "" {
			_, err := unit.FinishCacheMaintenance(ctx)
			return err
		}
		return nil
	})
}

// maintenanceRepairLeadDays is how far before a corrected date its causal
// repair window starts (RepairHistoricalDependencies: date minus 17 days through
// the tenant-local today).
const maintenanceRepairLeadDays = 17

// maintenanceToday is the tenant-local date the absorption rule judges the run
// against. Tests replace it.
var maintenanceToday = func(s *DB) string { return s.Today() }

// absorbAppliedDirty clears the durable dirty entries that a foreground refresh
// of this process already applied at exactly that generation and whose whole
// repair window this run recomputes: date-17 >= from and to >= today. A
// correction repairs date-17 through today, and the run stops at a fixed end
// date, so a run that ends before today (or starts after date-17) would leave
// the rest of the window unrepaired once the entry is gone; those entries stay
// durable and reach the dependent stages. It runs when the aggregate phase has
// finished, so every later phase of the running recompute reads the absorbed
// dates' current aggregates; their baseline, sustained and readiness were
// written by the same foreground refresh. The caller holds cacheMu (which
// protects cacheAppliedGenerations); the comparison is made under the journal
// row lock, so a mutation committed after the foreground refresh carries a newer
// generation and stays dirty. Entries with a pending HRV repair and entries this
// process never applied (an older run, a restart) are kept as well.
func (s *DB) absorbAppliedDirty(ctx context.Context, from, to, today string) (int, error) {
	if to < today {
		return 0, nil // the run does not reach today: no window is fully covered
	}
	absorbed := 0
	_, err := s.withCacheMaintenanceTx(ctx, func(tx pgx.Tx, state *CacheMaintenanceState) error {
		var candidates []string
		for date, generation := range state.Dirty {
			if date >= from && date <= to && subtractDays(date, maintenanceRepairLeadDays) >= from &&
				generation != 0 && s.cacheAppliedGenerations[date] == generation {
				candidates = append(candidates, date)
			}
		}
		if len(candidates) == 0 {
			return nil
		}
		sort.Strings(candidates)
		rows, err := tx.Query(ctx, `SELECT SUBSTRING(key, $2::integer) FROM settings WHERE key = ANY(SELECT $1 || day FROM unnest($3::text[]) AS dates(day))`,
			hrvRepairKeyPrefix, len(hrvRepairKeyPrefix)+1, candidates)
		if err != nil {
			return err
		}
		repairPending := map[string]bool{}
		for rows.Next() {
			var date string
			if err := rows.Scan(&date); err != nil {
				rows.Close()
				return err
			}
			repairPending[date] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, date := range candidates {
			if !repairPending[date] {
				delete(state.Dirty, date)
				absorbed++
			}
		}
		return nil
	})
	return absorbed, err
}

// undeliveredDirtyDates returns, sorted, the dirty dates whose current
// generation has not been submitted to the dependent stages by this process, and
// records them as submitted. A date dirtied again carries a newer generation and
// is returned again. Ledger entries of dates that are no longer dirty are pruned.
func (s *DB) undeliveredDirtyDates(dirty map[string]uint64) []string {
	s.maintenanceSubmittedMu.Lock()
	defer s.maintenanceSubmittedMu.Unlock()
	if s.maintenanceSubmitted == nil {
		s.maintenanceSubmitted = make(map[string]uint64)
	}
	for date := range s.maintenanceSubmitted {
		if _, ok := dirty[date]; !ok {
			delete(s.maintenanceSubmitted, date)
		}
	}
	var dates []string
	for date, generation := range dirty {
		if s.maintenanceSubmitted[date] == generation {
			continue
		}
		s.maintenanceSubmitted[date] = generation
		dates = append(dates, date)
	}
	sort.Strings(dates)
	return dates
}

// noteDirtyClaimed records generations that a coordinator pass has captured and
// is deriving: they are handed over for the purposes of undeliveredDirtyDates,
// so a maintenance finish does not pend them a second time. A failed pass keeps
// its batch for retry, and a completed one clears the durable entry, which
// prunes the ledger.
func (s *DB) noteDirtyClaimed(captured map[string]uint64) {
	if len(captured) == 0 {
		return
	}
	s.maintenanceSubmittedMu.Lock()
	defer s.maintenanceSubmittedMu.Unlock()
	if s.maintenanceSubmitted == nil {
		s.maintenanceSubmitted = make(map[string]uint64)
	}
	for date, generation := range captured {
		if generation > s.maintenanceSubmitted[date] {
			s.maintenanceSubmitted[date] = generation
		}
	}
}

func (s *DB) rebuildMaintenanceDependencies(ctx context.Context, date, tz string) error {
	points, err := s.computeReadinessHistoryAt(ctx, 1, date)
	if err != nil {
		return err
	}
	for _, p := range points {
		if p.Date != date {
			continue
		}
		if _, err := s.pool.Exec(ctx, `UPDATE daily_scores SET readiness=$2, score_version=$3 WHERE date=$1`, date, p.Score, ScoreVersion); err != nil {
			return err
		}
	}

	if date >= s.Today() {
		return nil // Only completed historical days receive synthetic EOD rows.
	}
	return s.repairHistoricalEnergyDate(ctx, date, tz)
}

// RepairHistoricalDependencies recomputes the causal suffix after a correction.
// Calendar lookbacks are retained; each date yields to foreground mutations.
func (s *DB) RepairHistoricalDependencies(ctx context.Context, dates []string, tz string, today time.Time) error {
	from, to, ok := readinessRedesignRoutineWindow(dates, today)
	if !ok {
		return nil
	}
	// Chronic's 14-day forward target consumes Recovery's additional three nights.
	fromTime, _ := time.Parse(isoDate, from)
	from = fromTime.AddDate(0, 0, -(health.ChronicLoadForwardWindowDays + 3 - readinessRedesignRoutineLookbackDays)).Format(isoDate)
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return err
	}
	for _, phase := range []string{"baseline", "sustained", "recovery", "passive", "acute", "chronic", "derived"} {
		var ladder maintenanceLadder // reduced spans after rollbacks and timeouts
		for date := from; date <= to; {
			if err := s.cacheMu.LockBackground(ctx); err != nil {
				return err
			}
			last, unitTimeout, err := maintenanceUnitEndCapped(phase, date, to, ladder.capFor(phase, date))
			if err != nil {
				s.cacheMu.Unlock()
				return err
			}
			unitCtx, cancel := context.WithTimeout(ctx, unitTimeout)
			unitCtx = markMaintenanceUnit(unitCtx)
			err = func() error {
				defer s.cacheMu.Unlock()
				return s.runCacheTransaction(unitCtx, func(unit *DB) error {
					return unit.runMaintenanceUnit(unitCtx, phase, date, last, tz, loc, from, to)
				})
			}()
			retryable := err != nil && maintenanceRetryable(ctx, unitCtx, err)
			cancel()
			if err != nil {
				if smaller := maintenanceSmallerSpan(daysBetween(date, last)); retryable && smaller > 0 {
					log.Printf("repair %s %s..%s rolled back (%v); retrying in units of %d dates", phase, date, last, err, smaller)
					ladder.stepDown(phase, smaller, last)
					continue
				}
				return fmt.Errorf("repair %s %s: %w", phase, date, err)
			}
			date, err = addDay(last)
			if err != nil {
				return err
			}
		}
	}

	return nil
}
