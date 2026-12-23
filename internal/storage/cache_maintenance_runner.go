package storage

import (
	"context"
	"errors"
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

// MaintenanceOption adjusts one RunCacheMaintenance call.
type MaintenanceOption func(*maintenanceOptions)

type maintenanceOptions struct{ noAbsorb bool }

// WithoutAbsorption keeps every dirty entry durable at the phase transition.
// Use it when the tenant timezone is unset: the runner's location is then only
// a UTC stand-in, while the repair stages judge dates in the process location.
func WithoutAbsorption() MaintenanceOption {
	return func(o *maintenanceOptions) { o.noAbsorb = true }
}

// RunCacheMaintenance resumes startup recovery without holding the cache lock
// across the historical range. The caller runs one installation-wide worker.
// finish must synchronously refresh Today and drain durable dirty generations.
func (s *DB) RunCacheMaintenance(ctx context.Context, tz string, finish func([]string) error, opts ...MaintenanceOption) (retErr error) {
	var options maintenanceOptions
	for _, opt := range opts {
		opt(&options)
	}
	if err := s.reconcileHRVRepairDirty(ctx); err != nil {
		return fmt.Errorf("restore HRV repair obligations: %w", err)
	}
	state, err := s.LoadCacheMaintenance(ctx)
	if err != nil {
		return err
	}
	if state, err = s.narrowClampedMaintenanceRange(ctx, state); err != nil {
		return err
	}
	if state.TargetIdentity != CacheMaintenanceIdentity() && (state.CompletedIdentity != CacheMaintenanceIdentity() || state.TargetIdentity != "") {
		from, to, empty, err := s.CacheMaintenanceDateRange(ctx)
		if err != nil {
			return err
		}
		if empty {
			// An obsolete interrupted target has nothing left to walk. Drop it
			// as an empty tenant would have none, keeping dirty work, so the
			// next run is a plain no-op instead of repeating these checks.
			// With no target there is nothing to settle: skip the journal
			// transaction so a repeated run writes nothing.
			if state.TargetIdentity != "" {
				if state, err = s.settleObsoleteMaintenanceTarget(ctx); err != nil {
					return err
				}
			}
			if len(state.Dirty) == 0 {
				return nil
			}
		} else {
			state, err = s.BeginCacheMaintenance(ctx, from, to)
			if err != nil {
				return err
			}
		}
	} else if state.TargetIdentity == "" && state.CompletedIdentity == CacheMaintenanceIdentity() {
		// Certified identity without trusted per-phase components (completed by
		// a binary that predates them): record them so the next bump can be
		// selective. Writes nothing when they are already there.
		if err := s.recordIdleCacheMaintenancePhases(ctx); err != nil {
			return err
		}
	}
	if state.TargetIdentity != "" {
		// A resumed cursor must not sit in a phase the stored selection skips.
		if state, err = s.alignCacheMaintenanceSelection(ctx); err != nil {
			return err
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
	// The stored zone as the run started, to notice a change before absorption.
	startZone, err := s.GetSettingStrict("timezone")
	if err != nil {
		return fmt.Errorf("read timezone setting: %w", err)
	}
	if state.TargetIdentity != "" && state.Phase == CacheMaintenancePhaseAggregates && !options.noAbsorb {
		// A large dirty journal joins this run's aggregate phase instead of
		// waiting for the Today coordinator (cache_maintenance_catchup.go).
		if err := s.catchUpDirtyAggregates(ctx, loc); err != nil {
			return err
		}
	}
	var ladder maintenanceLadder // reduced spans after rollbacks and timeouts
	var timer *maintenanceTimer  // phase/run timing log lines; nil without a target
	if state.TargetIdentity != "" {
		timer = newMaintenanceTimer(state.TargetIdentity)
		defer func() {
			result := "ok"
			if retErr != nil {
				result = "error"
			}
			timer.finish(result)
		}()
	}
	for state.NextDate != "" {
		if ran, next, err := s.runParallelMaintenanceLanes(ctx, state, tz, loc, timer); err != nil {
			return err
		} else if ran {
			state = next
			continue
		}
		date := state.NextDate
		unitStart := time.Now()
		if err := s.cacheMu.LockBackground(ctx); err != nil {
			return err
		}
		var (
			unitPhase   string
			unitDates   int
			unitRetried bool
			hold        time.Duration
			held        = time.Now()
		)
		err = func() error {
			defer s.cacheMu.Unlock()
			defer func() { hold = time.Since(held) }()
			// Read protection after acquiring the gate: a foreground mutation
			// may have completed while this background unit was waiting.
			current, err := s.LoadCacheMaintenance(ctx)
			if err != nil {
				return err
			}
			unitPhase = current.Phase
			last, unitTimeout := date, 30*time.Second
			if current.Phase != "aggregates" || maintenanceAggregatesRange {
				if last, unitTimeout, err = maintenanceUnitEndCapped(current.Phase, date, current.EndDate, ladder.capFor(current.Phase, date)); err != nil {
					return err
				}
			}
			layers := allGridLayers
			if current.Phase == CacheMaintenancePhaseGrid {
				if layers, err = s.maintenanceGridLayers(ctx, current); err != nil {
					return err
				}
			}
			// The dates this unit must not write, decided under the gate: a
			// durable foreground flag or an applied generation of this process.
			var protected map[string]bool
			if current.Phase == "aggregates" && maintenanceAggregatesRange {
				protected = make(map[string]bool)
				for d := date; d <= last; {
					if current.ForegroundDates[d] || s.cacheAppliedGenerations[d] != 0 {
						protected[d] = true
					}
					if d, err = addDay(d); err != nil {
						return err
					}
				}
			}
			unitCtx, cancel := context.WithTimeout(ctx, unitTimeout)
			defer cancel()
			unitCtx = withGridLayers(markMaintenanceUnit(unitCtx), layers)
			err = s.runCacheTransaction(unitCtx, func(unit *DB) error {
				if current.Phase == "aggregates" && maintenanceAggregateBeforeLock != nil {
					maintenanceAggregateBeforeLock(date, last)
				}
				if current.Phase == "aggregates" && maintenanceAggregatesRange {
					return unit.rebuildHistoricalAggregateRange(unitCtx, date, last, protected)
				}
				if current.Phase == "aggregates" {
					if current.ForegroundDates[date] || s.cacheAppliedGenerations[date] != 0 {
						return nil
					}
					// A foreground writer may have flagged the date after the gate
					// read: decide eligibility again under the journal row lock,
					// which the rebuild then keeps until the unit commits.
					locked, err := lockCacheMaintenanceRow(unitCtx, unit.pool.(*cacheTransaction))
					if err != nil {
						return err
					}
					if locked.ForegroundDates[date] {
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
					unitRetried = true
					return nil
				}
				return fmt.Errorf("maintenance %s %s: %w", current.Phase, date, err)
			}
			unitDates = daysBetween(date, last) // inclusive span

			next, err := addDay(last)
			if err != nil {
				return err
			}
			// The tenant-local date comes from the runner's already validated
			// location, not from another settings read that could fall back to UTC.
			today := maintenanceNow().In(loc).Format(isoDate)
			versions := currentCacheMaintenanceVersions()
			state, err = s.withCacheMaintenancePhasesTx(ctx, func(tx pgx.Tx, st *CacheMaintenanceState, phases *cachePhasesDoc) error {
				wasAggregates := st.Phase == CacheMaintenancePhaseAggregates
				// Absorption assumes the whole correction path is recomputed after
				// the aggregate phase. A selective run recomputes only part of it
				// (and never starts at aggregates), so every dirty entry stays
				// durable for the ordinary dirty-date repair.
				selective := phases.selectionHonoured(*st)
				if err := advanceCacheMaintenancePhasesState(st, phases, versions, next, txCacheBounds(ctx, tx)); err != nil {
					return err
				}
				if wasAggregates && st.Phase != CacheMaintenancePhaseAggregates {
					if selective {
						log.Printf("cache maintenance: dirty-date absorption disabled (selective run)")
						return nil
					}
					// Every aggregate unit is done and the gate is still held.
					// Absorption and the phase transition commit together: a failed
					// absorption leaves the cursor in the aggregate phase and the
					// retry repeats both.
					if options.noAbsorb {
						log.Printf("cache maintenance: dirty-date absorption disabled (tenant timezone unset)")
						return nil
					}
					if !s.absorptionZoneUnchanged(ctx, tx, startZone, loc) {
						// Fail safe: every entry stays durable, the transition still
						// commits. That only costs extra work, never a lost update.
						log.Printf("cache maintenance: dirty-date absorption skipped (tenant timezone changed or unreadable during the run)")
						return nil
					}
					if _, err := s.absorbAppliedDirtyTx(ctx, tx, st, today); err != nil {
						return fmt.Errorf("absorb applied dirty dates: %w", err)
					}
				}
				return nil
			})
			return err
		}()
		if err != nil {
			return err
		}
		if timer != nil {
			timer.unit(unitPhase, unitDates, unitStart, hold, unitRetried)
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
	}
	// finish only wakes the dependent stages; it is never given dates. The
	// coordinator captures the durable journal itself (every dirty date with its
	// generation, atomically) and completes exactly what it captured, so the
	// journal is the single source of truth: a requeue after a wait timeout, an
	// ingest pass already deriving a generation, or a date dirtied again can never
	// be pended twice or lost by a stale snapshot taken here.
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

// narrowClampedMaintenanceRange finishes the settle of a journal whose range
// started before EarliestPlausibleHealthDate: loading clamped FromDate to the
// cutoff, but the real history may start years later, and every remaining phase
// would still walk the empty stretch. It moves FromDate to the first valid
// source date (the CacheMaintenanceDateRange query) and NextDate up to it only
// when the cursor is earlier, so progress already past it is preserved.
func (s *DB) narrowClampedMaintenanceRange(ctx context.Context, state CacheMaintenanceState) (CacheMaintenanceState, error) {
	if state.TargetIdentity == "" || state.FromDate != EarliestPlausibleHealthDate {
		return state, nil
	}
	first, _, empty, err := s.CacheMaintenanceDateRange(ctx)
	if err != nil {
		return state, err
	}
	if !empty && first <= state.FromDate {
		return state, nil
	}
	return s.withCacheMaintenanceTx(ctx, func(_ pgx.Tx, st *CacheMaintenanceState) error {
		if st.TargetIdentity == "" || st.FromDate != EarliestPlausibleHealthDate {
			return nil
		}
		if empty || first > st.EndDate {
			// No plausible source date lies inside the journal's range, so there
			// is nothing for the historical phases to walk. Complete the cursor
			// the way an empty range does and keep every dirty obligation: the
			// finish step still drains them before the identity is published.
			st.Phase = CacheMaintenancePhaseComplete
			st.NextDate = ""
			return nil
		}
		st.FromDate = first
		if st.Phase != CacheMaintenancePhaseComplete && st.NextDate != "" && st.NextDate < first {
			st.NextDate = first
		}
		return nil
	})
}

// settleObsoleteMaintenanceTarget clears an interrupted target whose
// calculation identity is no longer current when the source has no plausible
// date to walk. The cursor, phase and range go with it (a cursor without a
// target is invalid); dirty obligations and the completed identity stay.
func (s *DB) settleObsoleteMaintenanceTarget(ctx context.Context) (CacheMaintenanceState, error) {
	return s.withCacheMaintenancePhasesTx(ctx, func(_ pgx.Tx, st *CacheMaintenanceState, phases *cachePhasesDoc) error {
		if st.TargetIdentity == "" || st.TargetIdentity == CacheMaintenanceIdentity() {
			return nil
		}
		phases.Selective = nil
		st.TargetIdentity = ""
		st.Phase = ""
		st.FromDate, st.NextDate, st.EndDate = "", "", ""
		st.ForegroundDates = make(map[string]bool)
		return nil
	})
}

// maintenanceRepairLeadDays is how far before a corrected date its causal
// repair window starts (RepairHistoricalDependencies: date minus 17 days through
// the tenant-local today).
const maintenanceRepairLeadDays = 17

// maintenanceNow is the clock the absorption rule judges the run against, read
// in the runner's tenant location. Tests replace it.
var maintenanceNow = time.Now

// maintenanceZoneRead reads the stored timezone inside the transition's journal
// transaction, behind a savepoint so a failed read cannot abort the transition.
// Tests replace it.
var maintenanceZoneRead = func(ctx context.Context, tx pgx.Tx) (string, error) {
	save, err := tx.Begin(ctx)
	if err != nil {
		return "", err
	}
	var value *string
	err = save.QueryRow(ctx, `SELECT value FROM settings WHERE key = 'timezone'`).Scan(&value)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		_ = save.Rollback(ctx)
		return "", err
	}
	if cerr := save.Commit(ctx); cerr != nil {
		return "", cerr
	}
	if value == nil {
		return "", nil
	}
	return *value, nil
}

// absorptionZoneUnchanged reports whether absorption may use the runner's
// location: the stored zone must be readable, unchanged since the run started,
// and, when set, the runner's own zone. Absence is the caller's default-then-UTC
// fallback and is only trusted if it was absent at the start as well.
func (s *DB) absorptionZoneUnchanged(ctx context.Context, tx pgx.Tx, startZone string, loc *time.Location) bool {
	current, err := maintenanceZoneRead(ctx, tx)
	if err != nil {
		return false
	}
	if current != startZone {
		return false
	}
	return current == "" || current == loc.String()
}

// maintenanceAbsorbHook lets a test fail the absorption step.
var maintenanceAbsorbHook func() error

// absorbAppliedDirtyTx clears the durable dirty entries that a foreground refresh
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
func (s *DB) absorbAppliedDirtyTx(ctx context.Context, tx pgx.Tx, state *CacheMaintenanceState, today string) (int, error) {
	if maintenanceAbsorbHook != nil {
		if err := maintenanceAbsorbHook(); err != nil {
			return 0, err
		}
	}
	from, to := state.FromDate, state.EndDate
	if to < today {
		return 0, nil // the run does not reach today: no window is fully covered
	}
	var candidates []string
	for date, generation := range state.Dirty {
		if date >= from && date <= to && subtractDays(date, maintenanceRepairLeadDays) >= from &&
			generation != 0 && s.cacheAppliedGenerations[date] == generation {
			candidates = append(candidates, date)
		}
	}
	if len(candidates) == 0 {
		return 0, nil
	}
	sort.Strings(candidates)
	rows, err := tx.Query(ctx, `SELECT SUBSTRING(key, $2::integer) FROM settings WHERE key = ANY(SELECT $1 || day FROM unnest($3::text[]) AS dates(day))`,
		hrvRepairKeyPrefix, len(hrvRepairKeyPrefix)+1, candidates)
	if err != nil {
		return 0, err
	}
	repairPending := map[string]bool{}
	for rows.Next() {
		var date string
		if err := rows.Scan(&date); err != nil {
			rows.Close()
			return 0, err
		}
		repairPending[date] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	absorbed := 0
	for _, date := range candidates {
		if !repairPending[date] {
			delete(state.Dirty, date)
			absorbed++
		}
	}
	return absorbed, nil
}

func (s *DB) rebuildMaintenanceDependencies(ctx context.Context, date, tz string) error {
	points, err := s.computeReadinessHistoryAt(ctx, 1, date)
	if err != nil {
		return err
	}
	scored := false
	for _, p := range points {
		if p.Date != date {
			continue
		}
		scored = true
		if _, err := s.execBriefingWrite(ctx, `UPDATE daily_scores SET readiness=$2, score_version=$3 WHERE date=$1`, date, readinessColumn(p), ScoreVersion); err != nil {
			return err
		}
	}
	if !scored { // no readiness input of its own left (clearWithdrawnReadiness)
		if err := s.clearWithdrawnReadiness(ctx, []string{date}); err != nil {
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
	timer := newRepairTimer(from, to)
	result := "error"
	defer func() { timer.finish(result) }()
	run := &repairRun{s: s, from: from, to: to, tz: tz, loc: loc, dirty: dates}
	if release := s.tryParallelRepair(); release != nil {
		defer release()
		if err := run.runLanes(ctx, timer); err != nil {
			return err
		}
		result = "ok"
		return nil
	}
	run.lock, run.unlock = s.cacheMu.LockBackground, s.cacheMu.Unlock
	for _, phase := range repairPhaseOrder {
		if err := run.runPhase(ctx, phase, timer); err != nil {
			return err
		}
	}
	result = "ok"
	return nil
}

// repairPhaseOrder is the sequential (parallelism 1) order.
var repairPhaseOrder = []string{"baseline", "sustained", "recovery", "passive", "acute", "chronic", "derived", "grid"}

// repairRun is one RepairHistoricalDependencies window.
type repairRun struct {
	s        *DB
	from, to string
	tz       string
	loc      *time.Location
	lock     func(context.Context) error // acquires cacheMu in background mode
	unlock   func()                      // releases what lock acquired
	kind     string                      // log and error prefix; "" = "repair"
	selected func(phase string) bool     // nil = every phase runs
	layers   gridLayerSet                // grid layers of a maintenance run (0: all; a repair always runs all)
	dirty    []string                    // dirty-date repair: the corrected dates (nil: a full maintenance run)
}

func (r *repairRun) label() string {
	if r.kind == "" {
		return "repair"
	}
	return r.kind
}

// runs reports whether phase is part of this run.
func (r *repairRun) runs(phase string) bool { return r.selected == nil || r.selected(phase) }

// runPhase runs every unit of phase over the window: unit sizing, per-phase
// rollback ladder, timeout and error wrapping are the same on every path.
func (r *repairRun) runPhase(ctx context.Context, phase string, timer *maintenanceTimer) error {
	s, from, to := r.s, r.from, r.to
	var ladder maintenanceLadder // reduced spans after rollbacks and timeouts
	if phase == CacheMaintenancePhaseGrid && r.dirty != nil {
		// A dirty-date repair never rewrites a settled grid day: those dates
		// are only noted, the rest is rebuilt from the oldest recent one.
		if err := r.lock(ctx); err != nil {
			return err
		}
		var start string
		err := func() error {
			defer r.unlock()
			// A pulse borrowed from the watch is an extra: its failure must not
			// hold back the days. The next repair tries again.
			if err := s.runCacheTransaction(ctx, func(unit *DB) error {
				return fillRecentWorkoutPulse(ctx, unit.pool.(*cacheTransaction), to)
			}); err != nil {
				log.Printf("%s: %v", r.label(), err)
			}
			return s.runCacheTransaction(ctx, func(unit *DB) error {
				var err error
				start, err = unit.settleGridDirty(ctx, r.dirty, to)
				return err
			})
		}()
		if err != nil {
			return fmt.Errorf("%s %s: %w", r.label(), phase, err)
		}
		if start == "" {
			return nil
		}
		from = start
	}
	for date := from; date <= to; {
		unitStart := time.Now()
		if err := r.lock(ctx); err != nil {
			return err
		}
		held := time.Now()
		last, unitTimeout, err := maintenanceUnitEndCapped(phase, date, to, ladder.capFor(phase, date))
		if err != nil {
			r.unlock()
			return err
		}
		unitCtx, cancel := context.WithTimeout(ctx, unitTimeout)
		unitCtx = markMaintenanceUnit(unitCtx)
		if r.layers != 0 && r.dirty == nil {
			unitCtx = withGridLayers(unitCtx, r.layers)
		}
		var hold time.Duration
		err = func() error {
			defer func() { hold = time.Since(held); r.unlock() }()
			return s.runCacheTransaction(unitCtx, func(unit *DB) error {
				if repairUnitHook != nil {
					if err := repairUnitHook(unitCtx, phase, date, last); err != nil {
						return err
					}
				}
				return unit.runMaintenanceUnit(unitCtx, phase, date, last, r.tz, r.loc, from, to)
			})
		}()
		retryable := err != nil && maintenanceRetryable(ctx, unitCtx, err)
		cancel()
		if err != nil {
			if smaller := maintenanceSmallerSpan(daysBetween(date, last)); retryable && smaller > 0 {
				log.Printf("%s %s %s..%s rolled back (%v); retrying in units of %d dates", r.label(), phase, date, last, err, smaller)
				timer.unit(phase, 0, unitStart, hold, true)
				ladder.stepDown(phase, smaller, last)
				continue
			}
			return fmt.Errorf("%s %s %s: %w", r.label(), phase, date, err)
		}
		timer.unit(phase, daysBetween(date, last), unitStart, hold, false)
		date, err = addDay(last)
		if err != nil {
			return err
		}
	}
	return nil
}
