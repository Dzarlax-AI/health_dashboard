package main

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"

	"health-receiver/internal/ctxdb"
	"health-receiver/internal/handler"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

func registerHealthIngest(ctx context.Context, mux *http.ServeMux, mgr *tenants.Manager, ingest *handler.Handler, sleepEnabled bool) func(context.Context) error {
	ingest.Register(mux)
	wake := newSleepWake()
	ingest.SetSleepRolloutWake(wake.Notify)
	registerSleepRollout(mux, mgr, sleepEnabled, wake.Notify)
	replayCtx, stopReplay := context.WithCancel(ctx)
	waitReplay := ingest.StartPendingReplay(replayCtx)
	stopAndShutdown := func(ctx context.Context) error {
		return shutdownIngest(ctx, ingest, stopReplay, waitReplay)
	}
	if !mgr.UsesIsolatedPools() {
		return stopAndShutdown
	}
	ingest.EnableSleepCandidateBatches(sleepEnabled)
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSleepRolloutWorker(workerCtx, mgr, ingest, sleepEnabled, wake)
	}()
	return func(ctx context.Context) error {
		stop()
		select {
		case <-done:
			return stopAndShutdown(ctx)
		case <-ctx.Done():
			// Still close the ingest lanes so they stop taking work.
			_ = shutdownIngest(ctx, ingest, stopReplay, func() {})
			return ctx.Err()
		}
	}
}

// shutdownIngest stops the pending replay and drains the ingest lanes within
// ctx. A replay page blocked behind a tenant lock must not outlast the
// shutdown deadline: when ctx expires first, the handler is still told to
// close (so lanes stop taking record work) and the deadline error is returned
// without waiting for the replay.
func shutdownIngest(ctx context.Context, ingest *handler.Handler, stopReplay func(), waitReplay func()) error {
	stopReplay()
	replayDone := make(chan struct{})
	go func() {
		waitReplay()
		close(replayDone)
	}()
	select {
	case <-replayDone:
		return ingest.Shutdown(ctx)
	case <-ctx.Done():
		_ = ingest.Shutdown(ctx)
		return ctx.Err()
	}
}

func registerSleepRollout(mux *http.ServeMux, mgr *tenants.Manager, enabled bool, onAccepted func()) {
	if !enabled || !mgr.UsesIsolatedPools() {
		return
	}
	mux.HandleFunc("POST /health/sleep/v2", mgr.IngestAuth(handler.SleepRolloutHandler(func(r *http.Request) (*storage.DB, bool) {
		db, schema := ctxdb.FromContext(r.Context()), ctxdb.SchemaFromContext(r.Context())
		if mgr.VerifyTenantContract(r.Context(), schema, db) != nil {
			return nil, false
		}
		return db, true
	}, onAccepted)))
}

const (
	// sleepRolloutIdleInterval is the poll period while the last pass found no
	// work. Durable batches stay the source of truth: an in-process wake only
	// shortens latency, and a lost wake is covered by this poll.
	sleepRolloutIdleInterval = 15 * time.Second
	// sleepRolloutBusyInterval applies after a pass that found or processed
	// work (or failed), so a backlog drains quickly.
	sleepRolloutBusyInterval = time.Second
	// sleepRolloutModeTTL bounds how stale the per-tenant mode setting may be.
	// A wake bypasses the cache so a freshly enabled tenant is served at once.
	sleepRolloutModeTTL = 60 * time.Second
)

// sleepWake is a per-process, coalescing wake signal for the rollout worker.
type sleepWake struct{ ch chan struct{} }

func newSleepWake() *sleepWake { return &sleepWake{ch: make(chan struct{}, 1)} }

// Notify never blocks; a pending signal already guarantees a full pass.
func (w *sleepWake) Notify() {
	select {
	case w.ch <- struct{}{}:
	default:
	}
}

// sleepModeCache memoizes the per-tenant rollout mode for a short TTL.
type sleepModeCache struct {
	mu      sync.Mutex
	entries map[*storage.DB]sleepModeEntry
}

type sleepModeEntry struct {
	mode string
	at   time.Time
}

// get returns the cached mode or reads it. A failed read is not cached and
// reports "off" for this pass only, so a transient error cannot disable the
// tenant for a whole TTL; the next pass reads again.
func (c *sleepModeCache) get(db *storage.DB, now time.Time, force bool, read func() (string, error)) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[*storage.DB]sleepModeEntry{}
	}
	if e, ok := c.entries[db]; ok && !force && now.Sub(e.at) < sleepRolloutModeTTL {
		return e.mode
	}
	mode, err := read()
	if err != nil {
		delete(c.entries, db)
		return "off"
	}
	c.entries[db] = sleepModeEntry{mode: mode, at: now}
	return mode
}

// retain drops entries for pools that are no longer active, so a reopened
// tenant pool does not keep its predecessor alive in the cache.
func (c *sleepModeCache) retain(active map[string]*storage.DB) {
	c.mu.Lock()
	defer c.mu.Unlock()
	keep := make(map[*storage.DB]bool, len(active))
	for _, db := range active {
		keep[db] = true
	}
	for db := range c.entries {
		if !keep[db] {
			delete(c.entries, db)
		}
	}
}

// sleepRolloutSchedule runs pass until ctx ends. A pass runs at start, on each
// wake (fresh=true) and when the timer fires (fresh=false). pass reports
// whether it found work, which selects the busy interval for the next wait.
func sleepRolloutSchedule(ctx context.Context, wake <-chan struct{},
	newTimer func(time.Duration) (<-chan time.Time, func()),
	pass func(fresh bool) bool) {
	fresh := false
	for {
		interval := sleepRolloutIdleInterval
		if pass(fresh) {
			interval = sleepRolloutBusyInterval
		}
		tick, stop := newTimer(interval)
		select {
		case <-ctx.Done():
			stop()
			return
		case <-wake:
			fresh = true
		case <-tick:
			fresh = false
		}
		stop()
	}
}

func realSleepTimer(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

func runSleepRolloutWorker(ctx context.Context, mgr *tenants.Manager, ingest *handler.Handler, prepare bool, wake *sleepWake) {
	modes := &sleepModeCache{}
	sleepRolloutSchedule(ctx, wake.ch, realSleepTimer, func(fresh bool) bool {
		return sleepRolloutPass(ctx, mgr.ActiveDBs(ctx), ingest, prepare, modes, fresh, time.Now)
	})
}

// sleepRolloutPass visits every active tenant once and reports whether any
// work was processed or failed (and therefore should be retried soon).
func sleepRolloutPass(ctx context.Context, dbs map[string]*storage.DB, ingest *handler.Handler, prepare bool, modes *sleepModeCache, fresh bool, now func() time.Time) bool {
	worked := false
	modes.retain(dbs)
	for _, db := range dbs {
		if ctx.Err() != nil {
			return worked
		}
		// Drain a bounded number per pass, independently of the prepare mode.
		unit, cancel := context.WithTimeout(ctx, 30*time.Second)
		for range 16 {
			processed, err := ingest.ProcessSleepCandidateMetrics(unit, db)
			if err != nil && ctx.Err() == nil {
				log.Print("sleep rollout: mixed metrics are pending retry")
			}
			if err != nil {
				worked = true
			}
			if err != nil || !processed {
				break
			}
			worked = true
		}
		cancel()
		mode := modes.get(db, now(), fresh, func() (string, error) {
			preparing, err := db.SleepRolloutPreparing(ctx)
			if err != nil || !preparing {
				return "off", err
			}
			return "prepare", nil
		})
		if !prepare || (mode != "prepare" && mode != "serve") {
			continue
		}
		unit, cancel = context.WithTimeout(ctx, 30*time.Second)
		processed, err := db.RunSleepRolloutNext(unit, now)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Print("sleep rollout: a prepared receipt is pending retry")
		}
		if err != nil || processed {
			worked = true
		}
	}
	return worked
}
