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

// runLanes runs the phases as the three lanes of
// cacheMaintenancePhaseConsumers: A = baseline -> sustained -> derived,
// B = (recovery || acute) -> chronic, C = passive. Recovery reads the sleep days
// baseline writes, so it starts once lane A has finished baseline. One run-wide recorder keeps
// the first error and cancels every lane at once; all goroutines are joined
// before it returns. At most repairLanes() units hold a slot (and so a
// transaction) at a time; a lane waiting for its prerequisites holds none.
func (r *repairRun) runLanes(ctx context.Context, timer *maintenanceTimer) error {
	timer.enableLanes()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		once  sync.Once
		first error
	)
	fail := func(err error) {
		once.Do(func() { first = err; cancel() })
	}
	group := new(int) // one comparable token per run: lock group key
	slots := make(chan struct{}, r.s.repairLanes())
	r.lock = func(c context.Context) error {
		select {
		case slots <- struct{}{}:
		case <-c.Done():
			return c.Err()
		}
		if err := r.s.cacheMu.LockBackgroundGroup(c, group); err != nil {
			<-slots
			return err
		}
		return nil
	}
	r.unlock = func() {
		r.s.cacheMu.Unlock()
		<-slots
	}
	// seq runs phases in order and reports its error to the recorder before
	// returning, so no join delays the cancellation of the other lanes.
	seq := func(phases ...string) bool {
		lane := timer.lane()
		defer timer.merge(lane)
		for _, p := range phases {
			if ctx.Err() != nil {
				return false
			}
			if !r.runs(p) {
				continue
			}
			if err := r.runPhase(ctx, p, lane); err != nil {
				fail(err)
				return false
			}
		}
		return true
	}
	var wg sync.WaitGroup
	goLane := func(fn func()) {
		wg.Add(1)
		go func() { defer wg.Done(); fn() }()
	}
	baselineDone := make(chan struct{}) // closed only when baseline succeeded
	goLane(func() {
		if !seq("baseline") {
			return
		}
		close(baselineDone)
		seq("sustained", "derived", "grid")
	})
	goLane(func() {
		// Chronic reads Recovery's and Acute's output over the whole window.
		var inner sync.WaitGroup
		var okRecovery, okAcute bool
		inner.Add(2)
		go func() {
			defer inner.Done()
			select {
			case <-baselineDone:
				okRecovery = seq("recovery")
			case <-ctx.Done():
			}
		}()
		go func() { defer inner.Done(); okAcute = seq("acute") }()
		inner.Wait()
		if okRecovery && okAcute {
			seq("chronic")
		}
	})
	goLane(func() { seq("passive") })
	wg.Wait()
	if first == nil && ctx.Err() != nil {
		// The parent context ended without a lane error.
		return ctx.Err()
	}
	return first
}
