package storage

import (
	"context"
	"errors"
	"log"
	"sort"
	"time"
)

// maintenanceCatchUpMinDates is the dirty-journal size from which a full
// recompute takes the dirty dates into its own aggregate phase instead of
// leaving them all to the Today coordinator. Tests lower it.
var maintenanceCatchUpMinDates = 64

// maintenanceCatchUpChunkDates is the number of dirty dates one catch-up unit
// (one gate hold, one transaction) rebuilds.
var maintenanceCatchUpChunkDates = 32

var errCatchUpTargetChanged = errors.New("cache maintenance target changed during catch-up")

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
// start, and the run reaching tenant-local today), this rebuilds their
// aggregates with the historical writer in bounded units, the same writer the
// aggregate phase uses for every other date, and records each rebuilt
// generation as applied by this process. The existing absorption at the end of
// the aggregate phase then clears exactly those generations, and the later
// phases of the same run recompute their dependants. A date mutated again
// carries a newer generation and stays dirty, as does a date with a repair
// marker the unit did not consume. A failed unit is rolled back and ends the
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
	log.Printf("cache maintenance catch-up: rebuilding %d dirty dates in the aggregate phase", len(candidates))
	started := time.Now()
	done := 0
	for start := 0; start < len(candidates); start += maintenanceCatchUpChunkDates {
		end := min(start+maintenanceCatchUpChunkDates, len(candidates))
		chunk := candidates[start:end]
		rebuilt, err := s.catchUpDirtyUnit(ctx, state.TargetIdentity, chunk)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("cache maintenance catch-up: stopped after %d/%d dates (%v); the rest stays with the Today coordinator", done, len(candidates), err)
			return nil
		}
		done += rebuilt
		if end == len(candidates) || (start/maintenanceCatchUpChunkDates)%32 == 31 {
			log.Printf("cache maintenance catch-up: %d/%d dates in %s", done, len(candidates), time.Since(started).Round(time.Millisecond))
		}
	}
	return nil
}

// catchUpDirtyUnit rebuilds one chunk under the gate and records the
// generations it rebuilt once the transaction has committed.
func (s *DB) catchUpDirtyUnit(ctx context.Context, target string, chunk []string) (int, error) {
	if err := s.cacheMu.LockBackground(ctx); err != nil {
		return 0, err
	}
	defer s.cacheMu.Unlock()
	unitCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	unitCtx = markMaintenanceUnit(unitCtx)
	generations := make(map[string]uint64, len(chunk))
	err := s.runCacheTransaction(unitCtx, func(unit *DB) error {
		// The generation is read under the journal row lock, which a source
		// mutation must take to commit its dirty marker: the rebuild below
		// reads every mutation up to exactly this generation.
		locked, err := lockCacheMaintenanceRow(unitCtx, unit.pool.(*cacheTransaction))
		if err != nil {
			return err
		}
		if locked.TargetIdentity != target || locked.Phase != CacheMaintenancePhaseAggregates {
			return errCatchUpTargetChanged
		}
		eligible := make([]string, 0, len(chunk))
		for _, date := range chunk {
			generation := locked.Dirty[date]
			if generation == 0 || s.cacheAppliedGenerations[date] == generation {
				continue
			}
			generations[date] = generation
			eligible = append(eligible, date)
		}
		if len(eligible) == 0 {
			return nil
		}
		return unit.rebuildHistoricalAggregateDates(unitCtx, eligible, eligible[0], eligible[len(eligible)-1])
	})
	if err != nil {
		return 0, err
	}
	if s.cacheAppliedGenerations == nil {
		s.cacheAppliedGenerations = make(map[string]uint64)
	}
	for date, generation := range generations {
		s.cacheAppliedGenerations[date] = generation
	}
	return len(generations), nil
}
