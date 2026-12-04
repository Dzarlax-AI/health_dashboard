package storage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Top-level COMMIT answers other than a confirmed rollback leave the outcome
// unknown: nothing is replayed. A confirmed rollback replays per date.
func TestBaselineRangeWriterCommitOutcomes(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	loc := time.UTC
	const from, to = "2024-03-01", "2024-03-12"
	seedBaselineParityFixture(t, db, loc, from, to, 3, 60)
	resetBaselineColumn(t, db)
	perDateBaselineRange(t, ctx, db, from, to, loc)
	want := baselineSnapshot(t, db)
	resetBaselineColumn(t, db)
	initial := baselineSnapshot(t, db)

	for _, code := range []string{"08007", "40003", "08006"} {
		fallbacks := baselineRangeFallbacks.Load()
		pool := &sustainedCommitErrPool{storagePool: db.pool, err: &pgconn.PgError{Code: code}, failFirst: 1}
		err := (&DB{pool: pool}).upsertBaselineHROvernightRangeContext(ctx, from, to, loc)
		var pgErr *pgconn.PgError
		if !errors.Is(err, errBaselineCommitUnknown) || !errors.As(err, &pgErr) || pgErr.Code != code {
			t.Fatalf("%s commit: err = %v, want errBaselineCommitUnknown wrapping the PgError", code, err)
		}
		if baselineRangeFallbacks.Load() != fallbacks {
			t.Fatalf("%s commit triggered a replay", code)
		}
	}
	compareBaselineSnapshots(t, "unknown commit stores nothing", initial, baselineSnapshot(t, db))

	for _, replay := range []error{pgx.ErrTxCommitRollback, &pgconn.PgError{Code: "40001"}, &pgconn.PgError{Code: "40P01"}} {
		resetBaselineColumn(t, db)
		fallbacks := baselineRangeFallbacks.Load()
		pool := &sustainedCommitErrPool{storagePool: db.pool, err: replay, failFirst: 1}
		if err := (&DB{pool: pool}).upsertBaselineHROvernightRangeContext(ctx, from, to, loc); err != nil {
			t.Fatalf("%v: %v", replay, err)
		}
		if baselineRangeFallbacks.Load() != fallbacks+1 {
			t.Fatalf("%v: no fallback", replay)
		}
		compareBaselineSnapshots(t, "replay", want, baselineSnapshot(t, db))
	}
}

// Inside a caller's transaction a failed SAVEPOINT or RELEASE is fatal, keeps its
// cause, and is never replayed in the possibly aborted parent.
func TestBaselineRangeWriterFailedSavepointIsFatal(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	loc := time.UTC
	const from, to = "2024-03-01", "2024-03-12"
	seedBaselineParityFixture(t, db, loc, from, to, 3, 60)
	resetBaselineColumn(t, db)
	before := baselineSnapshot(t, db)

	for _, tc := range []struct {
		code      string
		failBegin bool
	}{{"40001", false}, {"40P01", false}, {"08007", false}, {"25P02", true}} {
		tx, err := db.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		unit := &DB{pool: &cacheTransaction{Tx: &sustainedSavepointFailTx{Tx: tx, err: &pgconn.PgError{Code: tc.code}, failBegin: tc.failBegin}, ctx: ctx}}
		fallbacks := baselineRangeFallbacks.Load()
		err = unit.upsertBaselineHROvernightRangeContext(ctx, from, to, loc)
		_ = tx.Rollback(context.Background())
		var pgErr *pgconn.PgError
		if !errors.Is(err, errBaselineCommitUnknown) || !errors.As(err, &pgErr) || pgErr.Code != tc.code {
			t.Fatalf("%s: err = %v, want errBaselineCommitUnknown wrapping the cause", tc.code, err)
		}
		if baselineRangeFallbacks.Load() != fallbacks {
			t.Fatalf("%s: replayed after a failed savepoint", tc.code)
		}
	}
	compareBaselineSnapshots(t, "failed savepoint stores nothing", before, baselineSnapshot(t, db))
}
