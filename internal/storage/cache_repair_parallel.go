package storage

import (
	"context"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
)

// DefaultRepairParallelism is the lane count RepairHistoricalDependencies uses
// when a DB has no explicit setting. 1 selects the strictly sequential path.
const DefaultRepairParallelism = 3

// repairParallelProcess is the process-wide permit: one parallel repair at a
// time, so several tenants do not occupy every core and connection together.
var repairParallelProcess atomic.Bool

// repairUnitHook, when set by a test, runs inside every repair unit's
// transaction before the writer; a returned error fails the unit. Nil in
// production.
var repairUnitHook func(ctx context.Context, phase, from, to string) error

// SetRepairParallelism sets how many lanes RepairHistoricalDependencies may
// run (values below 1 select the default, 1 the sequential path). Call it
// before the DB is shared.
func (s *DB) SetRepairParallelism(n int) { s.repairParallelism = n }

// envRepairParallelism is HEALTH_REPAIR_PARALLELISM (1 = sequential), the
// operator switch that needs no rebuild; 0 when unset or invalid.
var envRepairParallelism = func() int {
	n, err := strconv.Atoi(os.Getenv("HEALTH_REPAIR_PARALLELISM"))
	if err != nil || n < 1 {
		return 0
	}
	return n
}()

func (s *DB) repairLanes() int {
	if s.repairParallelism >= 1 {
		return s.repairParallelism
	}
	if envRepairParallelism >= 1 {
		return envRepairParallelism
	}
	return DefaultRepairParallelism
}

// tryAcquireParallelRunPermit takes the tenant-wide parallel run permit
// without waiting. Whoever holds it is the only parallel run of this tenant.
func (s *DB) tryAcquireParallelRunPermit() bool {
	return s.parallelRunPermit.CompareAndSwap(false, true)
}

func (s *DB) releaseParallelRunPermit() { s.parallelRunPermit.Store(false) }

// tryParallelRepair returns a release func when this repair may run in lanes:
// parallelism above 1, the tenant permit and the process permit both free. It
// never waits: with a permit taken the caller runs the sequential path (the
// startup path waits for the Today coordinator, which calls this repair, so a
// wait could deadlock). nil means sequential.
func (s *DB) tryParallelRepair() func() {
	if s.repairLanes() < 2 || !s.tryAcquireParallelRunPermit() {
		return nil
	}
	if !repairParallelProcess.CompareAndSwap(false, true) {
		s.releaseParallelRunPermit()
		return nil
	}
	return func() {
		repairParallelProcess.Store(false)
		s.releaseParallelRunPermit()
	}
}

// runLanes runs the phases as the three independent lanes of
// cacheMaintenancePhaseConsumers: A = baseline -> sustained -> derived,
// B = (recovery || acute) -> chronic, C = passive. The first error cancels the
// other lanes; every goroutine is joined before it returns, and the first
// (root-cause) error is the result.
func (r *repairRun) runLanes(ctx context.Context, timer *maintenanceTimer) error {
	timer.enableLanes()
	group := new(int) // one comparable token per run: lock group key
	r.lock = func(c context.Context) error { return r.s.cacheMu.LockBackgroundGroup(c, group) }
	seq := func(phases ...string) func(context.Context) error {
		return func(c context.Context) error {
			lane := timer.lane()
			defer timer.merge(lane)
			for _, p := range phases {
				if err := r.runPhase(c, p, lane); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return runCancelOnFirstError(ctx,
		seq("baseline", "sustained", "derived"),
		func(c context.Context) error {
			// Chronic reads Recovery's and Acute's output over the whole window.
			if err := runCancelOnFirstError(c, seq("recovery"), seq("acute")); err != nil {
				return err
			}
			return seq("chronic")(c)
		},
		seq("passive"),
	)
}

// runCancelOnFirstError runs fns concurrently with a shared cancelable
// context, waits for all of them and returns the first error reported.
func runCancelOnFirstError(ctx context.Context, fns ...func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
	)
	for _, fn := range fns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(ctx); err != nil {
				once.Do(func() { first = err; cancel() })
			}
		}()
	}
	wg.Wait()
	return first
}
