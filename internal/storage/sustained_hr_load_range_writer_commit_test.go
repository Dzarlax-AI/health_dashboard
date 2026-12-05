package storage

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// sustainedCommitErrPool hands out real transactions; the first failFirst of
// them roll back for real and then answer COMMIT with err, so the data stays
// consistent for either classification. begins counts top-level Begin calls.
type sustainedCommitErrPool struct {
	storagePool
	err       error
	failFirst int
	begins    atomic.Int64
}

func (p *sustainedCommitErrPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.storagePool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if int(p.begins.Add(1)) <= p.failFirst {
		return &sustainedCommitErrTx{Tx: tx, err: p.err}, nil
	}
	return tx, nil
}

type sustainedCommitErrTx struct {
	pgx.Tx
	err error
}

func (x *sustainedCommitErrTx) Commit(ctx context.Context) error {
	if err := x.Tx.Rollback(ctx); err != nil {
		return err
	}
	return x.err
}

// sustainedSavepointFailTx is a real top-level transaction whose savepoints fail
// RELEASE with err (after rolling the savepoint back), or fail to open at all.
type sustainedSavepointFailTx struct {
	pgx.Tx
	err       error
	failBegin bool
}

func (x *sustainedSavepointFailTx) Begin(ctx context.Context) (pgx.Tx, error) {
	if x.failBegin {
		return nil, x.err
	}
	nested, err := x.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &sustainedCommitErrTx{Tx: nested, err: x.err}, nil
}

func TestSustainedCommitClassification(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		rolledBk bool
	}{
		{"pgx commit rollback", pgx.ErrTxCommitRollback, true},
		{"serialization failure", &pgconn.PgError{Code: "40001"}, true},
		{"deadlock", &pgconn.PgError{Code: "40P01"}, true},
		{"transaction resolution unknown", &pgconn.PgError{Code: "08007"}, false},
		{"statement completion unknown", &pgconn.PgError{Code: "40003"}, false},
		{"connection failure", &pgconn.PgError{Code: "08006"}, false},
		{"transport", errors.New("unexpected EOF"), false},
	} {
		if got := commitKnownRolledBack(tc.err); got != tc.rolledBk {
			t.Errorf("%s: rolled back = %v, want %v", tc.name, got, tc.rolledBk)
		}
	}
}

func TestSustainedRangeWriterCommitOutcomes(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	loc := time.UTC
	const from, to = "2024-03-01", "2024-03-12"
	seedSustainedParityFixture(t, db, loc, from, to, 5, 20)
	enableCapture(t, db)
	resetSustainedOutputs(t, db)
	perDateSustainedRange(t, ctx, db, from, to, loc)
	want, wantReceipts := baselineSnapshot(t, db), sustainedReceipts(t, db)
	resetSustainedOutputs(t, db)
	initial, initialReceipts := baselineSnapshot(t, db), sustainedReceipts(t, db)

	// Unknown outcomes stop the range with nothing replayed or stored.
	for _, code := range []string{"08007", "40003", "08006"} {
		fallbacks := sustainedRangeFallbacks.Load()
		pool := &sustainedCommitErrPool{storagePool: db.pool, err: &pgconn.PgError{Code: code}, failFirst: 1}
		err := (&DB{pool: pool}).upsertSustainedHRLoadRangeContext(ctx, from, to, loc)
		var pgErr *pgconn.PgError
		if !errors.Is(err, errSustainedCommitUnknown) || !errors.As(err, &pgErr) || pgErr.Code != code {
			t.Fatalf("%s commit: err = %v, want errSustainedCommitUnknown wrapping the PgError", code, err)
		}
		if sustainedRangeFallbacks.Load() != fallbacks || pool.begins.Load() != 1 {
			t.Fatalf("%s commit triggered a replay (%d begins)", code, pool.begins.Load())
		}
	}
	compareSustained(t, "unknown commit stores nothing", initial, baselineSnapshot(t, db), initialReceipts, sustainedReceipts(t, db))

	// A confirmed rollback replays per date, every date in its own transaction.
	fallbacks := sustainedRangeFallbacks.Load()
	pool := &sustainedCommitErrPool{storagePool: db.pool, err: pgx.ErrTxCommitRollback, failFirst: 1}
	if err := (&DB{pool: pool}).upsertSustainedHRLoadRangeContext(ctx, from, to, loc); err != nil {
		t.Fatal(err)
	}
	if sustainedRangeFallbacks.Load() != fallbacks+1 {
		t.Fatal("confirmed rollback did not fall back")
	}
	if dates := int64(12); pool.begins.Load() != 1+dates {
		t.Fatalf("begins = %d, want the chunk plus one transaction per replayed date (%d)", pool.begins.Load(), 1+dates)
	}
	compareSustained(t, "replay", want, baselineSnapshot(t, db), wantReceipts, sustainedReceipts(t, db))
}

// Inside a caller's transaction a failed SAVEPOINT or RELEASE leaves the parent
// aborted: the writer must not replay, and must report the failure.
func TestSustainedRangeWriterFailedSavepointDoesNotReplay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	loc := time.UTC
	const from, to = "2024-03-01", "2024-03-12"
	seedSustainedParityFixture(t, db, loc, from, to, 5, 20)
	enableCapture(t, db)
	resetSustainedOutputs(t, db)
	before, beforeReceipts := baselineSnapshot(t, db), sustainedReceipts(t, db)

	for _, tc := range []struct {
		code      string
		failBegin bool
	}{{"40001", false}, {"40P01", false}, {"08007", false}, {"25P02", true}} {
		tx, err := db.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		unit := &DB{pool: &cacheTransaction{Tx: &sustainedSavepointFailTx{Tx: tx, err: &pgconn.PgError{Code: tc.code}, failBegin: tc.failBegin}, ctx: ctx}}
		fallbacks, released := sustainedRangeFallbacks.Load(), sustainedRangeChunksReleased.Load()
		err = unit.upsertSustainedHRLoadRangeContext(ctx, from, to, loc)
		_ = tx.Rollback(context.Background())
		var pgErr *pgconn.PgError
		if !errors.Is(err, errSustainedReleaseFailed) || !errors.As(err, &pgErr) || pgErr.Code != tc.code {
			t.Fatalf("%s: err = %v, want errSustainedReleaseFailed wrapping the PgError", tc.code, err)
		}
		if sustainedRangeFallbacks.Load() != fallbacks || sustainedRangeChunksReleased.Load() != released {
			t.Fatalf("%s: replayed or counted a chunk after a failed savepoint", tc.code)
		}
	}
	compareSustained(t, "failed savepoint stores nothing", before, baselineSnapshot(t, db), beforeReceipts, sustainedReceipts(t, db))

	// A successful release inside a caller transaction is counted separately from
	// durable top-level commits.
	released, durable := sustainedRangeChunksReleased.Load(), sustainedRangeChunks.Load()
	if err := db.runCacheTransaction(ctx, func(unit *DB) error {
		return unit.upsertSustainedHRLoadRangeContext(ctx, from, to, loc)
	}); err != nil {
		t.Fatal(err)
	}
	if sustainedRangeChunksReleased.Load() != released+1 || sustainedRangeChunks.Load() != durable {
		t.Fatal("savepoint release must count as released, not durable")
	}
}

// REAL parity depends on the simple protocol; any other mode fails before work.
func TestSustainedRangeWriterRequiresSimpleProtocol(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cfg := db.pool.(*pgxpool.Pool).Config().Copy()
	for _, mode := range []pgx.QueryExecMode{pgx.QueryExecModeCacheStatement, pgx.QueryExecModeExec} {
		cfg.ConnConfig.DefaultQueryExecMode = mode
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		binary := &DB{pool: pool}
		err = binary.upsertSustainedHRLoadRangeContext(ctx, "2024-03-01", "2024-03-02", time.UTC)
		if !errors.Is(err, errSustainedNeedsSimpleProtocol) {
			t.Errorf("mode %v: err = %v", mode, err)
		}
		// also through a transaction of that pool
		tx, terr := pool.Begin(ctx)
		if terr != nil {
			t.Fatal(terr)
		}
		unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
		if err := unit.upsertSustainedHRLoadRangeContext(ctx, "2024-03-01", "2024-03-02", time.UTC); !errors.Is(err, errSustainedNeedsSimpleProtocol) {
			t.Errorf("mode %v (transaction): err = %v", mode, err)
		}
		_ = tx.Rollback(ctx)
		pool.Close()
	}
	if err := db.upsertSustainedHRLoadRangeContext(ctx, "2024-03-01", "2024-03-02", time.UTC); err != nil {
		t.Fatalf("simple protocol pool: %v", err)
	}
}

// The batched write stores the load as decimal text cast to real. It must equal
// the per-date writer for midpoints between two reals, negative zero and
// extremes, where float8->real and numeric->real casts can differ.
func TestSustainedRangeWriteMatchesPerDateRealRounding(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	var values []float64
	for _, bits := range []uint32{0x3f800000, 0x41200001, 0x42f6e979, 0x3dcccccd, 0x4b7fffff, 0x00800000, 0x7f7ffffe} {
		a := float64(math.Float32frombits(bits))
		b := float64(math.Float32frombits(bits + 1))
		mid := (a + b) / 2 // exactly between two reals
		values = append(values, mid, math.Nextafter(mid, 0), math.Nextafter(mid, math.Inf(1)), a)
	}
	values = append(values, 0, math.Copysign(0, -1), 1.5e-45, 3.4028235e38, 123456789.123456789, 0.1+0.2)

	dates := make([]string, len(values))
	for i := range values {
		dates[i] = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format(isoDate)
	}
	insert := func() {
		if _, err := db.pool.Exec(ctx, `DELETE FROM daily_scores`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date) SELECT unnest($1::text[])`, dates); err != nil {
			t.Fatal(err)
		}
	}
	insert()
	for i, v := range values {
		res := SustainedHRLoadResult{SustainedHRLoadZ: v, Flags: []string{}}
		if err := db.writeSustainedHRLoadRowContext(ctx, dates[i], res); err != nil {
			t.Fatalf("per-date %v: %v", v, err)
		}
	}
	snap := func() []string {
		rows, err := db.pool.Query(ctx, `SELECT date||'|'||coalesce(sustained_hr_load::text,'null')||'|'||coalesce(stress_flags::text,'null') FROM daily_scores ORDER BY date`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var r string
			if err := rows.Scan(&r); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return out
	}
	want := snap()

	insert()
	plan := make([]*sustainedRangeDate, len(values))
	for i, v := range values {
		plan[i] = &sustainedRangeDate{n: i, date: dates[i], res: SustainedHRLoadResult{SustainedHRLoadZ: v, Flags: []string{},
			signalInputs: &stressSignalInputs{}}}
	}
	if err := db.sustainedRangeWrite(ctx, plan); err != nil {
		t.Fatal(err)
	}
	compareBaselineSnapshots(t, "real rounding", want, snap())
}

// A simple-protocol pool whose BeforeConnect hook switches the real connection to
// the extended protocol must be rejected on the connection that runs the chunk.
func TestSustainedRangeWriterRejectsHookSwitchedConnection(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	loc := time.UTC
	const from, to = "2024-03-01", "2024-03-05"
	seedSustainedParityFixture(t, db, loc, from, to, 5, 20)
	enableCapture(t, db)
	resetSustainedOutputs(t, db)
	before, beforeReceipts := baselineSnapshot(t, db), sustainedReceipts(t, db)

	cfg := db.pool.(*pgxpool.Pool).Config().Copy()
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	cfg.BeforeConnect = func(_ context.Context, cc *pgx.ConnConfig) error {
		cc.DefaultQueryExecMode = pgx.QueryExecModeCacheStatement
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := requireSustainedSimpleProtocol(pool); err != nil {
		t.Fatalf("pool config should look like simple protocol: %v", err)
	}
	fallbacks := sustainedRangeFallbacks.Load()
	err = (&DB{pool: pool}).upsertSustainedHRLoadRangeContext(ctx, from, to, loc)
	if !errors.Is(err, errSustainedNeedsSimpleProtocol) {
		t.Fatalf("err = %v, want errSustainedNeedsSimpleProtocol", err)
	}
	if sustainedRangeFallbacks.Load() != fallbacks {
		t.Fatal("hook-switched connection fell back to the per-date writer")
	}
	// inside a caller transaction (savepoint) as well
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	if err := unit.upsertSustainedHRLoadRangeContext(ctx, from, to, loc); !errors.Is(err, errSustainedNeedsSimpleProtocol) {
		t.Fatalf("nested err = %v", err)
	}
	// the per-date replay path checks its own connection too
	if err := unit.replaySustainedDate(ctx, from, loc); !errors.Is(err, errSustainedNeedsSimpleProtocol) {
		t.Fatalf("nested replay err = %v", err)
	}
	if err := (&DB{pool: pool}).replaySustainedDate(ctx, from, loc); !errors.Is(err, errSustainedNeedsSimpleProtocol) {
		t.Fatalf("standalone replay err = %v", err)
	}
	compareSustained(t, "rejected connection writes nothing", before, baselineSnapshot(t, db), beforeReceipts, sustainedReceipts(t, db))
}

// A rollback that cannot be confirmed (stalled or failed) is fatal and never
// replayed, and keeps both the sentinel and the cause.
type sustainedRollbackFailTx struct {
	pgx.Tx
	err error
	bad string
}

func (x *sustainedRollbackFailTx) Rollback(ctx context.Context) error {
	// The cleanup context must be live and bounded even after the work context died.
	if ctx.Err() != nil {
		x.bad = "rollback context already cancelled"
	}
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > rangeWriterCleanupTimeout {
		x.bad = "rollback context has no deadline within rangeWriterCleanupTimeout"
	}
	_ = x.Tx.Rollback(ctx)
	return x.err
}

type sustainedRollbackFailPool struct {
	storagePool
	err    error
	cancel context.CancelFunc // cancels the work context once the transaction is open
	txs    []*sustainedRollbackFailTx
}

func (p *sustainedRollbackFailPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.storagePool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if p.cancel != nil {
		p.cancel()
	}
	x := &sustainedRollbackFailTx{Tx: tx, err: p.err}
	p.txs = append(p.txs, x)
	return x, nil
}

func TestRangeWritersUnconfirmedRollbackIsFatal(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	loc := time.UTC
	const from, to = "2024-03-01", "2024-03-05"
	seedBaselineParityFixture(t, db, loc, from, to, 3, 60)
	seedSustainedParityFixture(t, db, loc, from, to, 5, 20)

	// a work error (cancelled work context) followed by a failing ROLLBACK
	cause := &pgconn.PgError{Code: "57P01"}
	workCtx, cancelWork := context.WithCancel(ctx)
	defer cancelWork()
	bp := &sustainedRollbackFailPool{storagePool: db.pool, err: cause, cancel: cancelWork}
	fallbacks := baselineRangeFallbacks.Load()
	err := (&DB{pool: bp}).upsertBaselineHROvernightRangeContext(workCtx, from, to, loc)
	var pgErr *pgconn.PgError
	if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "57P01" || !errors.Is(err, context.Canceled) {
		t.Fatalf("baseline: err = %v, want the rollback cause in the chain", err)
	}
	if !errors.Is(err, errBaselineCommitUnknown) {
		t.Fatalf("baseline: err = %v, want errBaselineCommitUnknown", err)
	}
	if baselineRangeFallbacks.Load() != fallbacks {
		t.Fatal("baseline replayed after an unconfirmed rollback")
	}
	checkRollbackCtx := func(label string) {
		if len(bp.txs) == 0 {
			t.Fatalf("%s: no transaction was rolled back", label)
		}
		for _, x := range bp.txs {
			if x.bad != "" {
				t.Fatalf("%s: %s", label, x.bad)
			}
		}
		bp.txs = nil
	}
	checkRollbackCtx("baseline")
	workCtx, cancelWork = context.WithCancel(ctx)
	defer cancelWork()
	bp.cancel = cancelWork
	fallbacks = sustainedRangeFallbacks.Load()
	err = (&DB{pool: bp}).upsertSustainedHRLoadRangeContext(workCtx, from, to, loc)
	if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "57P01" || !errors.Is(err, context.Canceled) {
		t.Fatalf("sustained: err = %v, want the rollback cause in the chain", err)
	}
	if !errors.Is(err, errSustainedCommitUnknown) {
		t.Fatalf("sustained: err = %v, want errSustainedCommitUnknown", err)
	}
	if sustainedRangeFallbacks.Load() != fallbacks {
		t.Fatal("sustained replayed after an unconfirmed rollback")
	}
	checkRollbackCtx("sustained")

	// the top-level per-date replay owns its transaction: an unconfirmed rollback
	// there is fatal and keeps both errors
	bp.cancel = nil
	rbCause := &pgconn.PgError{Code: "57P01"}
	bp.err = rbCause
	ctxBad, cancelBad := context.WithCancel(ctx)
	bp.cancel = cancelBad
	defer cancelBad()
	err = (&DB{pool: bp}).replaySustainedDate(ctxBad, from, loc)
	if err == nil || !errors.Is(err, errSustainedCommitUnknown) || !errors.As(err, &pgErr) || pgErr.Code != "57P01" || !errors.Is(err, context.Canceled) {
		t.Fatalf("replay: err = %v, want errSustainedCommitUnknown with the PgError and context.Canceled in the chain", err)
	}
	checkRollbackCtx("replay")
}

// A panic in the chunk's work must not leave a transaction open on a checked-out
// connection: the deferred guard rolls it back.
type sustainedPanicPool struct {
	storagePool
	armed bool
}

type sustainedPanicTx struct{ pgx.Tx }

func (p *sustainedPanicPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.storagePool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &sustainedPanicTx{Tx: tx}, nil
}

func (x *sustainedPanicTx) QueryRow(ctx context.Context, q string, a ...any) pgx.Row {
	panic("injected compute panic")
}

func (x *sustainedPanicTx) Query(ctx context.Context, q string, a ...any) (pgx.Rows, error) {
	panic("injected compute panic")
}

func TestRangeWritersPanicRollsBack(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	loc := time.UTC
	const from, to = "2024-03-01", "2024-03-05"
	seedBaselineParityFixture(t, db, loc, from, to, 3, 60)
	seedSustainedParityFixture(t, db, loc, from, to, 5, 20)
	resetBaselineColumn(t, db)
	resetSustainedOutputs(t, db)
	before, beforeReceipts := baselineSnapshot(t, db), sustainedReceipts(t, db)

	pool := db.pool.(*pgxpool.Pool)
	for name, run := range map[string]func(*DB) error{
		"sustained chunk":  func(d *DB) error { return d.upsertSustainedHRLoadRangeContext(ctx, from, to, loc) },
		"sustained replay": func(d *DB) error { return d.replaySustainedDate(ctx, from, loc) },
		"baseline chunk":   func(d *DB) error { return d.upsertBaselineHROvernightRangeContext(ctx, from, to, loc) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: expected the injected panic", name)
				}
			}()
			_ = run(&DB{pool: &sustainedPanicPool{storagePool: db.pool}})
		}()
		// the guard's rollback is synchronous; the connection must be back
		if n := pool.Stat().AcquiredConns(); n != 0 {
			t.Fatalf("%s: %d connections still checked out after a recovered panic", name, n)
		}
	}
	compareBaselineSnapshots(t, "panic stores nothing", before, baselineSnapshot(t, db))
	compareSustained(t, "panic stores nothing", before, baselineSnapshot(t, db), beforeReceipts, sustainedReceipts(t, db))
}

// analyzeFixtureTables refreshes statistics for the fixture tables only,
// schema-qualified, instead of the whole database.
func analyzeFixtureTables(t testing.TB, ctx context.Context, db *DB) {
	t.Helper()
	var schema string
	if err := db.pool.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"metric_points", "daily_scores", "health_records"} {
		if _, err := db.pool.Exec(ctx, `ANALYZE `+pgx.Identifier{schema, table}.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}
}

// sustainedSleepTx injects a long pg_sleep before the first query of a savepoint,
// on the context it is handed.
type sustainedSleepTx struct {
	pgx.Tx
	slept *atomic.Bool
}

func (x *sustainedSleepTx) Begin(ctx context.Context) (pgx.Tx, error) {
	nested, err := x.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &sustainedSleepTx{Tx: nested, slept: x.slept}, nil
}

func (x *sustainedSleepTx) sleep(ctx context.Context) {
	if x.slept.CompareAndSwap(false, true) {
		_, _ = x.Tx.Exec(ctx, `SELECT pg_sleep(30)`)
	}
}

func (x *sustainedSleepTx) Query(ctx context.Context, q string, a ...any) (pgx.Rows, error) {
	x.sleep(ctx)
	return x.Tx.Query(ctx, q, a...)
}

func (x *sustainedSleepTx) QueryRow(ctx context.Context, q string, a ...any) pgx.Row {
	x.sleep(ctx)
	return x.Tx.QueryRow(ctx, q, a...)
}

// A savepoint chunk must run on the range context, not the parent unit's longer
// one: a short range deadline ends a stalled chunk promptly.
func TestSustainedRangeWriterNestedChunkUsesRangeDeadline(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	parent, cancelParent := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelParent()
	loc := time.UTC
	const from, to = "2024-03-01", "2024-03-05"
	seedSustainedParityFixture(t, db, loc, from, to, 5, 20)
	resetSustainedOutputs(t, db)
	before, beforeReceipts := baselineSnapshot(t, db), sustainedReceipts(t, db)

	tx, err := db.pool.Begin(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	unit := &DB{pool: &cacheTransaction{Tx: &sustainedSleepTx{Tx: tx, slept: new(atomic.Bool)}, ctx: parent}}

	short, cancelShort := context.WithTimeout(parent, 1500*time.Millisecond)
	defer cancelShort()
	start := time.Now()
	err = unit.upsertSustainedHRLoadRangeContext(short, from, to, loc)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected the stalled chunk to fail")
	}
	if elapsed > 10*time.Second {
		t.Fatalf("returned after %v, want about the 1.5s range deadline", elapsed)
	}
	if parent.Err() != nil {
		t.Fatal("the parent context must not be affected")
	}
	_ = tx.Rollback(context.Background())
	compareSustained(t, "stalled nested chunk stores nothing", before, baselineSnapshot(t, db), beforeReceipts, sustainedReceipts(t, db))
}
