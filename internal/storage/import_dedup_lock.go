package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// importDedupLockKeySQL is the per-schema advisory lock that excludes the
// instant dedup tool (cmd/dedup_instant) from the two XML import steps that
// run outside the cache-maintenance journal lock: creating the running lease
// and resolving staged renderings against stored rows.
//
// Lock order: this advisory lock is always taken before the journal row lock
// and is never awaited: both sides use pg_try_advisory_*, so a holder fails
// the other side immediately instead of queueing behind it.
//   - Dedup holds it (session level) for its whole --apply run, checks under
//     it that no import lease is running, and only then takes the journal
//     row lock per window.
//   - Import lease creation and resolveEquivalentRenderings take it at
//     transaction level; promotion takes only the journal lock, as before.
//
// With dedup holding the key no new lease can start, and a lease that already
// exists makes dedup refuse, so an import can never resolve against a
// rendering that dedup later deletes and then reinsert it at promotion.
const importDedupLockKeySQL = `hashtextextended('health/xml-import-dedup/' || current_schema(), 0)`

// ErrInstantDedupRunning reports that cmd/dedup_instant holds the tenant's
// import exclusion lock. Retry the import after it finishes.
var ErrInstantDedupRunning = errors.New("instant dedup is running for this tenant; retry the import after it finishes")

// tryImportDedupXactLock takes the exclusion key for the caller's transaction.
func tryImportDedupXactLock(ctx context.Context, tx pgx.Tx) error {
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(`+importDedupLockKeySQL+`)`).Scan(&locked); err != nil {
		return fmt.Errorf("take import exclusion lock: %w", err)
	}
	if !locked {
		return ErrInstantDedupRunning
	}
	return nil
}
