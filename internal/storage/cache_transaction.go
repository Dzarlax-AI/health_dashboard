package storage

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// storagePool is the existing SQL surface of DB. Normal runtimes still use
// pgxpool.Pool. A maintenance unit uses a fresh DB bound to one transaction;
// synchronization fields and serving caches are never copied between DBs.
type storagePool interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
	Begin(context.Context) (pgx.Tx, error)
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error)
	Close()
}

// cacheTransaction forces every nested writer/read to share the unit's deadline,
// including legacy helpers which create their own context.Background deadlines.
type cacheTransaction struct {
	pgx.Tx
	ctx context.Context
	// decisionCapture memoizes the decision-journal capture flag for this
	// transaction only (decisionCaptureUnknown until first probed).
	decisionCapture atomic.Int32
}

const (
	decisionCaptureUnknown int32 = iota
	decisionCaptureEnabled
	decisionCaptureDisabled
)

func (t *cacheTransaction) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.Tx.Exec(t.ctx, sql, args...)
}
func (t *cacheTransaction) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.Tx.Query(t.ctx, sql, args...)
}
func (t *cacheTransaction) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	return t.Tx.QueryRow(t.ctx, sql, args...)
}
func (t *cacheTransaction) CopyFrom(_ context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error) {
	return t.Tx.CopyFrom(t.ctx, table, columns, source)
}
func (t *cacheTransaction) Begin(_ context.Context) (pgx.Tx, error) {
	nested, err := t.Tx.Begin(t.ctx)
	if err != nil {
		return nil, err
	}
	return &cacheTransaction{Tx: nested, ctx: t.ctx}, nil
}
func (t *cacheTransaction) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if options != (pgx.TxOptions{}) {
		return nil, fmt.Errorf("maintenance savepoint does not support transaction options")
	}
	return t.Begin(ctx)
}
func (t *cacheTransaction) SendBatch(_ context.Context, batch *pgx.Batch) pgx.BatchResults {
	return t.Tx.SendBatch(t.ctx, batch)
}
func (t *cacheTransaction) Commit(_ context.Context) error     { return t.Tx.Commit(t.ctx) }
func (t *cacheTransaction) Rollback(ctx context.Context) error { return t.Tx.Rollback(ctx) }
func (t *cacheTransaction) Close()                             {} // A unit does not own the runtime pool.

func (s *DB) runCacheTransaction(ctx context.Context, run func(*DB) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	// The cleanup runs while the caller still holds cacheMu: bound it, so an
	// unreachable server cannot hold the gate indefinitely.
	defer func() { _ = rollbackWithCleanupTimeout(ctx, tx) }()
	// Helpers that cannot return an error (GetSetting and the timezone readers)
	// substitute a default when their query fails. Inside a unit they report the
	// error here when it must reach the runner, so a deadlock they swallowed is
	// neither committed over nor replaced by the 25P02 of the next statement.
	poison := &unitSwallowed{}
	ctx = context.WithValue(ctx, unitSwallowedKey{}, poison)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	runErr := run(unit)
	if swallowed := poison.get(); swallowed != nil {
		// A fatal marker already carries its own outcome; anything else yields to
		// the root cause (the follow-on error of an aborted transaction is not
		// the failure).
		if runErr == nil || !maintenanceFatalMarker(runErr) {
			return swallowed
		}
	}
	if runErr != nil {
		return runErr
	}
	if err := s.commitBriefingWrite(ctx, tx); err != nil {
		return &cacheCommitError{err: err}
	}
	return nil
}

type unitSwallowedKey struct{}

// unitSwallowed keeps the first error that a default-substituting helper
// swallowed inside a unit and that maintenanceMustPropagate says must surface.
type unitSwallowed struct {
	mu  sync.Mutex
	err error
}

func (u *unitSwallowed) get() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.err
}

// noteSwallowedUnitError is called by helpers that return a default instead of
// an error. It only records inside a maintenance unit and only for errors that
// must propagate; everywhere else behaviour is unchanged.
func (s *DB) noteSwallowedUnitError(err error) {
	ct, ok := s.pool.(*cacheTransaction)
	if !ok || ct.ctx == nil || err == nil || !s.inMaintenanceUnit() || !maintenanceMustPropagate(ct.ctx, err) {
		return
	}
	if u, _ := ct.ctx.Value(unitSwallowedKey{}).(*unitSwallowed); u != nil {
		u.mu.Lock()
		if u.err == nil {
			u.err = err
		}
		u.mu.Unlock()
	}
}

// cacheCommitError marks an error returned by the outer COMMIT itself. Only
// such an error can leave the outcome unknown; any error before COMMIT was
// attempted means the transaction rolled back.
type cacheCommitError struct{ err error }

func (e *cacheCommitError) Error() string { return e.err.Error() }
func (e *cacheCommitError) Unwrap() error { return e.err }

// Source corrections hold the tenant journal before changing any points. Take
// the same lock before reading aggregate inputs so a second server cannot
// publish an older statement snapshot after the correction commits.
func (s *DB) withAggregatePublication(ctx context.Context, write func(*DB) error) error {
	run := func(unit *DB) error {
		if _, err := lockCacheMaintenanceRow(ctx, unit.pool.(*cacheTransaction)); err != nil {
			return err
		}
		return write(unit)
	}
	if _, ok := s.pool.(*cacheTransaction); ok {
		return run(s)
	}
	return s.runCacheTransaction(ctx, run)
}

type maintenanceOwnedKey struct{}

// markMaintenanceUnit tags a context as belonging to a transaction owned by the
// maintenance runner, which retries it smaller after a confirmed rollback. Only
// the runner sets it: a *cacheTransaction by itself is also a live read-only
// snapshot (sleep rollout history) or an ingest-side unit, and those keep the
// historical fallbacks.
func markMaintenanceUnit(ctx context.Context) context.Context {
	return context.WithValue(ctx, maintenanceOwnedKey{}, true)
}

// inMaintenanceUnit reports whether s reads through a transaction owned by the
// maintenance runner (explicit ownership, not the wrapper type).
func (s *DB) inMaintenanceUnit() bool {
	ct, ok := s.pool.(*cacheTransaction)
	if !ok || ct.ctx == nil {
		return false
	}
	owned, _ := ct.ctx.Value(maintenanceOwnedKey{}).(bool)
	return owned
}
