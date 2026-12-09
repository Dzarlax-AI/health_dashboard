package storage

import (
	"context"
	"log"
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
// start, and the run reaching tenant-local today), this runs the coordinator's
// own cache stage on them in bounded units: UpsertRecentCache, the live hourly
// and daily writer followed by the per-date overnight baseline and sustained
// load, without the readiness pass (the derived phase of this run recomputes
// it). The live writer, not the historical one, is deliberate: the two differ
// for some inputs (archive step samples, unlisted sleep_ metrics, a date
// without a daily row), and a protected date must end exactly as the
// coordinator would leave it. UpsertRecentCache records the generations it
// captured, so the existing absorption at the end of the aggregate phase
// clears exactly those, and the later phases recompute their dependants. A
// date mutated again carries a newer generation and stays dirty. A failed unit
// ends the catch-up: its dates simply stay with the coordinator, as before.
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
		if err := s.UpsertRecentCache(candidates[start:end], false); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("cache maintenance catch-up: stopped after %d/%d dates (%v); the rest stays with the Today coordinator", start, len(candidates), err)
			return nil
		}
		if end == len(candidates) || (start/maintenanceCatchUpChunkDates)%32 == 31 {
			log.Printf("cache maintenance catch-up: %d/%d dates in %s", end, len(candidates), time.Since(started).Round(time.Millisecond))
		}
	}
	return nil
}
