package storage

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sort"
	"time"
)

// maintenanceCatchUpMinDates is the dirty-journal size from which a full
// recompute takes the dirty dates into its own aggregate phase instead of
// leaving them all to the Today coordinator. Tests lower it.
var maintenanceCatchUpMinDates = 64

// maintenanceCatchUpChunkDates is the number of dirty dates one catch-up unit
// (one UpsertRecentCache call, one gate hold) rebuilds.
var maintenanceCatchUpChunkDates = 32

// catchUpAfterChunkHook, when set by a test, runs after each catch-up unit.
var catchUpAfterChunkHook func(done int)

// catchUpDirtyAggregates runs before the aggregate phase of a full recompute.
//
// BeginCacheMaintenance protects every date that is dirty when the run begins,
// so the aggregate phase skips it and the Today coordinator later rebuilds it
// date by date and then repairs its whole dependency window again. After a
// history upload that is thousands of dates (F5 on the 2026-12-09 stand:
// 4,328), and the startup run timed out waiting for that pass.
//
// When at least maintenanceCatchUpMinDates such dates lie where absorption can
// clear them (inside the run's range, the date minus 17 days not before its
// start, and the run reaching tenant-local today), this rebuilds them in
// bounded units with the coordinator's cache stage (catchUpUnit) plus the
// full-recompute cleanup, and records each rebuilt generation, so the
// existing absorption at the end of the aggregate phase clears exactly those
// and the later phases recompute their dependants. A date mutated again
// carries a newer generation and stays dirty. A failed unit ends the
// catch-up: its dates simply stay with the coordinator, as before.
func (s *DB) catchUpDirtyAggregates(ctx context.Context, loc *time.Location) error {
	state, err := s.LoadCacheMaintenance(ctx)
	if err != nil {
		return err
	}
	if state.TargetIdentity == "" || state.Phase != CacheMaintenancePhaseAggregates {
		return nil
	}
	today := maintenanceNow().In(loc).Format(isoDate)
	if state.EndDate < today {
		return nil // absorption could not clear anything this run rebuilds
	}
	if err := s.cacheMu.LockBackground(ctx); err != nil {
		return err
	}
	var candidates []string
	for date, generation := range state.Dirty {
		if date >= state.FromDate && date <= state.EndDate &&
			subtractDays(date, maintenanceRepairLeadDays) >= state.FromDate &&
			s.cacheAppliedGenerations[date] != generation {
			candidates = append(candidates, date)
		}
	}
	s.cacheMu.Unlock()
	if len(candidates) < maintenanceCatchUpMinDates {
		return nil
	}
	sort.Strings(candidates)
	log.Printf("cache maintenance catch-up: rebuilding %d dirty dates with the live cache stage", len(candidates))
	started := time.Now()
	for start := 0; start < len(candidates); start += maintenanceCatchUpChunkDates {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(start+maintenanceCatchUpChunkDates, len(candidates))
		if err := s.catchUpUnit(ctx, candidates[start:end], loc); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("cache maintenance catch-up: stopped after %d/%d dates (%v); the rest stays with the Today coordinator", start, len(candidates), err)
			return nil
		}
		if catchUpAfterChunkHook != nil {
			catchUpAfterChunkHook(end)
		}
		if end == len(candidates) || (start/maintenanceCatchUpChunkDates)%32 == 31 {
			log.Printf("cache maintenance catch-up: %d/%d dates in %s", end, len(candidates), time.Since(started).Round(time.Millisecond))
		}
	}
	return nil
}

// catchUpUnit is UpsertRecentCache without the readiness pass and the
// dashboard snapshot (this run's later phases do both), with two differences
// required for a date the full recompute will treat as rebuilt:
//
//   - in the same transaction as the live hourly and daily write, it deletes
//     the date's hourly cells without any point and clears the daily columns
//     whose inputs are gone (cache_maintenance_orphans.go). The live writer
//     alone keeps both; step_count hours stay, as everywhere;
//   - the generation recorded as applied is read under the journal row lock in
//     that transaction, so it is exactly the input the write read. A mutation
//     committed later carries a newer generation and keeps the date dirty.
//
// The overnight baseline and sustained load follow per date, as in
// UpsertRecentCache; a mutation in between also leaves a newer generation.
func (s *DB) catchUpUnit(ctx context.Context, dates []string, loc *time.Location) error {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	aliasCtx, cancelAlias := longCtx()
	aliases, err := stepAliasDates(aliasCtx, s.pool, dates)
	cancelAlias()
	if err != nil {
		return fmt.Errorf("resolve affected step dates: %w", err)
	}
	dates = uniqueStepDates(append(slices.Clone(dates), aliases...))
	dailySQL := liveDailySQL(s.legacySleepDBTEnabled())
	applied := make(map[string]uint64, len(dates))
	for _, date := range dates {
		unitCtx, cancel := longCtx()
		generation, err := s.rebuildCatchUpDate(unitCtx, date, dailySQL)
		cancel()
		if err != nil {
			return fmt.Errorf("aggregate refresh %s: %w", date, err)
		}
		nightCtx, nightCancel := longCtx()
		err = s.refreshRecentDeviceNights(nightCtx, date)
		nightCancel()
		if err != nil {
			return fmt.Errorf("device nights %s: %w", date, err)
		}
		if generation != 0 {
			applied[date] = generation
		}
	}
	// The next date ends the day of this one, so every night is written before the first reader.
	for _, date := range dates {
		if err := s.upsertBaselineHROvernightForDate(date, loc); err != nil {
			return fmt.Errorf("overnight baseline %s: %w", date, err)
		}
		if _, err := s.upsertSustainedHRLoadForDate(date, loc); err != nil {
			return fmt.Errorf("sustained HR load %s: %w", date, err)
		}
	}
	if s.cacheAppliedGenerations == nil {
		s.cacheAppliedGenerations = make(map[string]uint64)
	}
	for date, generation := range applied {
		s.cacheAppliedGenerations[date] = generation
	}
	return nil
}

// rebuildCatchUpDate publishes one date (rebuildRecentAggregateDate plus the
// cleanup) and returns its dirty generation as read under the journal lock,
// or 0 when the date was not dirty.
func (s *DB) rebuildCatchUpDate(ctx context.Context, date, dailySQL string) (uint64, error) {
	var generation uint64
	err := s.runCacheTransaction(ctx, func(unit *DB) error {
		state, err := lockCacheMaintenanceRow(ctx, unit.pool.(*cacheTransaction))
		if err != nil {
			return err
		}
		generation = state.Dirty[date]
		repaired, err := unit.prepareHRVRepair(ctx, date)
		if err != nil {
			return err
		}
		if err := unit.deleteOrphanHourlyRows(ctx, []string{date}); err != nil {
			return err
		}
		if err := unit.writeRecentHourlyCatalog(ctx, date); err != nil {
			return err
		}
		if err := unit.writeDailyScores(date, dailySQL); err != nil {
			return err
		}
		if err := unit.clearDailyMetricsWithoutInputs(ctx, []string{date}); err != nil {
			return err
		}
		if err := unit.clearSleepBlockWithoutHours(ctx, []string{date}); err != nil {
			return err
		}
		if repaired {
			return unit.acknowledgeHRVRepair(ctx, date)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return generation, nil
}
