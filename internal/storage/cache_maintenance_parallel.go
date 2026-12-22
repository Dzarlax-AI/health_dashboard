package storage

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

// phaseRank is a phase's position in the sequential order, -1 if unknown.
func phaseRank(phase string) int {
	for i, p := range cacheMaintenancePhaseOrder {
		if p == phase {
			return i
		}
	}
	return -1
}

// runParallelMaintenanceLanes runs the remaining phases after the aggregates
// as the lanes of runLanes, when the cursor stands at the start of a
// post-aggregate phase and the parallel permits are free. Otherwise it returns
// ran=false and the caller walks the next unit sequentially.
//
// The journal cursor does not move while the lanes run: every phase from the
// cursor's phase on is rewritten over the whole range, unit by unit in its own
// transaction, exactly as RepairHistoricalDependencies does. Only when every
// lane is done does one journal transaction move the cursor through the
// remaining phases, and only if the journal still stands where it stood when
// the lanes started (same target, phase, cursor and range). An interrupted run
// therefore leaves a valid sequential state: the next run, on either binary,
// repeats the post-aggregate phases from that phase's start. Writes are
// idempotent, so a repeat yields the same result. No per-phase cursors or new
// identity are needed.
func (s *DB) runParallelMaintenanceLanes(ctx context.Context, state CacheMaintenanceState, tz string, loc *time.Location, timer *maintenanceTimer) (bool, CacheMaintenanceState, error) {
	start := phaseRank(state.Phase)
	if start <= phaseRank(CacheMaintenancePhaseAggregates) || state.Phase == CacheMaintenancePhaseComplete ||
		state.NextDate == "" || state.NextDate != state.FromDate || state.TargetIdentity == "" || timer == nil {
		return false, state, nil
	}
	phases, err := s.loadCachePhasesSnapshot(ctx)
	if err != nil {
		return false, state, err
	}
	release := s.tryParallelRepair()
	if release == nil {
		return false, state, nil
	}
	captured := cloneCacheMaintenanceState(state)
	planned := remainingPhases(captured, phases, start)
	layers, err := s.maintenanceGridLayers(ctx, captured)
	if err != nil {
		release()
		return false, state, err
	}
	if planned[CacheMaintenancePhaseGrid] {
		log.Printf("cache maintenance: grid layers %s", layers)
	}
	run := &repairRun{
		s: s, from: state.FromDate, to: state.EndDate, tz: tz, loc: loc, kind: "maintenance",
		selected: func(phase string) bool { return planned[phase] }, layers: layers,
	}
	err = run.runLanes(ctx, timer)
	release() // before any finish callback: a waiting repair must not see it taken
	if err != nil {
		return false, state, err
	}
	// The sequential runner reads the clock after each unit (absorption's
	// tenant-local today); read it here too so the clock hook tests use to
	// inject a mid-run correction fires on this path as well.
	_ = maintenanceNow()
	versions := currentCacheMaintenanceVersions()
	selectionChanged := false
	next, err := s.withCacheMaintenancePhasesTx(ctx, func(tx pgx.Tx, st *CacheMaintenanceState, phases *cachePhasesDoc) error {
		if st.TargetIdentity != captured.TargetIdentity || st.Phase != captured.Phase || st.NextDate != captured.NextDate ||
			st.FromDate != captured.FromDate || st.EndDate != captured.EndDate {
			// Another writer moved the journal: leave its state untouched; the
			// loop continues from it.
			log.Printf("cache maintenance: journal moved during parallel phases (%s %s -> %s %s); not advancing", captured.Phase, captured.NextDate, st.Phase, st.NextDate)
			return nil
		}
		doc, err := loadGridLayersDoc(ctx, tx)
		if err != nil {
			return err
		}
		now := remainingPhases(*st, *phases, start)
		if !samePhaseSet(now, planned) || now[CacheMaintenancePhaseGrid] && !layers.covers(selectGridLayers(*st, *phases, doc, versions)) {
			// The selection changed while the lanes ran (another writer
			// replaced, invalidated or removed it): the lanes may have skipped
			// a phase or a grid layer that is now required. Leave the cursor at this phase's
			// start and report ran=false: the caller walks the next unit
			// sequentially, which moves the cursor into the phase (or restarts
			// the run) exactly as the sequential runner would, so the lanes
			// cannot be rejected again and again; they resume at the next
			// phase start with the current set.
			log.Printf("cache maintenance: phase selection changed during parallel phases; continuing sequentially")
			selectionChanged = true
			return nil
		}
		bounds := txCacheBounds(ctx, tx)
		for st.Phase != CacheMaintenancePhaseComplete && st.Phase != CacheMaintenancePhaseAggregates {
			before := st.Phase
			if err := advanceCacheMaintenancePhasesState(st, phases, versions, "", bounds); err != nil {
				return err
			}
			if st.Phase == before {
				return fmt.Errorf("cache maintenance phase %s did not advance", before)
			}
		}
		return nil
	})
	if err != nil {
		return false, state, err
	}
	if selectionChanged {
		return false, next, nil
	}
	return true, next, nil
}

// remainingPhases is the set of phases from rank start on that the journal
// state and per-phase document select.
func remainingPhases(st CacheMaintenanceState, phases cachePhasesDoc, start int) map[string]bool {
	set := map[string]bool{}
	for _, p := range cacheMaintenancePhaseOrder {
		if phaseRank(p) >= start && phases.phaseSelected(st, p) {
			set[p] = true
		}
	}
	return set
}

func samePhaseSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for p := range a {
		if !b[p] {
			return false
		}
	}
	return true
}

// loadCachePhasesSnapshot reads the per-phase document outside any journal
// transaction. The lanes only use it to choose phases; the transition
// re-reads it under the row lock.
func (s *DB) loadCachePhasesSnapshot(ctx context.Context) (cachePhasesDoc, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return cachePhasesDoc{}, fmt.Errorf("begin cache phases read: %w", err)
	}
	defer tx.Rollback(ctx)
	doc, _, err := loadCachePhasesDoc(ctx, tx)
	return doc, err
}
