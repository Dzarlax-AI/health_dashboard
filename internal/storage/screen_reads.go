package storage

import (
	"context"
	"sync"
	"sync/atomic"

	"health-receiver/internal/health"
)

// Read-only shared reads for server-driven screens.
//
// A screen request must not write rows or start background work: no readiness
// score save, no decision-journal receipt, no insight receipt, no AI
// regeneration, no held-energy write. The released routes keep their own
// effects at their own entry points; a read-only handle returns the same
// values without them. The values are the ones of the ordinary calculation,
// which the sleep rollout reader and the isolated graph reader already serve.

// ReadOnlyView returns a handle on the same database whose reads have no
// effects: they start no background save, record no decision-journal receipt
// (the ordinary calculation answers) and queue no insight receipt. Everything
// that reads through it, however deep, inherits that, because the effects are
// decided on the handle itself. Calling it on a read-only handle returns it.
//
// The handle shares the pool and the per-tenant read limits with the original.
// It carries only what reads need; it is never used to write.
func (s *DB) ReadOnlyView() *DB {
	if s == nil || s.readOnlyReads {
		return s
	}
	return &DB{
		profileGraphSchema:  s.profileGraphSchema,
		sleepRolloutTenant:  s.sleepRolloutTenant,
		servingTrace:        s.servingTrace,
		preserveNewerIngest: s.preserveNewerIngest,
		pool:                s.pool,
		readOnlyReads:       true,
		readOnlyOf:          s,
	}
}

// historyMutex is the per-tenant cap on concurrent active readiness-history
// reads. A read-only handle uses the one of the handle it was made from.
func (s *DB) historyMutex() *sync.Mutex {
	if s.readOnlyOf != nil {
		return &s.readOnlyOf.sleepReadinessHistoryMu
	}
	return &s.sleepReadinessHistoryMu
}

// readinessSaveStarts counts the background readiness saves started by cold
// readiness histories, so tests can prove a read did not start one.
var readinessSaveStarts atomic.Int64

// ReadinessSaveStarts is the number of background readiness saves this process
// has started (an observability counter; tests compare it before and after).
func ReadinessSaveStarts() int64 { return readinessSaveStarts.Load() }

// GetHealthBriefingReadOnly is GetHealthBriefing without its effects: no
// background readiness save on a cold cache and no decision-journal receipt.
func (s *DB) GetHealthBriefingReadOnly(lang string) (*health.BriefingResponse, error) {
	return s.ReadOnlyView().GetHealthBriefing(lang)
}

// GetReadinessHistoryReadOnly is GetReadinessHistoryWithProvenance without the
// background save of a cold cache: same points, same provenance.
func (s *DB) GetReadinessHistoryReadOnly(ctx context.Context, outputDays int) ([]health.ReadinessPoint, string, error) {
	return s.ReadOnlyView().GetReadinessHistoryWithProvenance(ctx, outputDays)
}
