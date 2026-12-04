package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// replayPhases are the phases a runner replays after an unknown commit outcome.
var replayPhases = []string{"recovery", "passive", "acute", "chronic", "derived"}

func runPhaseUnits(t *testing.T, db *DB, phases []string, from, to string, loc *time.Location) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	for _, phase := range phases {
		for date := from; date <= to; {
			last, _, err := maintenanceUnitEnd(phase, date, to)
			if err != nil {
				t.Fatal(err)
			}
			d, l := date, last
			if err := db.runCacheTransaction(ctx, func(unit *DB) error {
				return unit.runMaintenanceUnit(ctx, phase, d, l, "Europe/Belgrade", loc, from, to)
			}); err != nil {
				t.Fatalf("%s %s: %v", phase, date, err)
			}
			date, _ = addDay(last)
		}
	}
}

// Replaying a unit that already committed (the runner requeues after an unknown
// commit outcome) must leave every table and every decision receipt as it was.
func TestMaintenanceUnitReplayIsIdempotent(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-04-30" // spans the spring DST change
	db, cleanup := testDB(t)
	defer cleanup()
	loc := seedPhaseChunkFixture(t, db, from, to)
	runFullMaintenance(t, db)
	want := phaseOutputs(t, db)
	for _, tbl := range []string{"target_snapshots", "feature_snapshots", "naive_baselines", "energy_snapshots", "hdbt_decision_inputs"} {
		if len(want[tbl]) < 100 {
			t.Fatalf("fixture too weak: %s has %d rows", tbl, len(want[tbl]))
		}
	}
	for _, phase := range replayPhases {
		runPhaseUnits(t, db, []string{phase}, from, to, loc)
		comparePhaseOutputs(t, "replay of "+phase, want, phaseOutputs(t, db))
	}
}

// unknownCommitPool commits the n-th transaction that wrote target_snapshots and
// then reports SQLSTATE 08007, which is what a lost COMMIT acknowledgement looks like.
type unknownCommitPool struct {
	storagePool
	failAt int32
	seen   atomic.Int32
	fired  atomic.Bool
}

func (p *unknownCommitPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.storagePool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &unknownCommitTx{Tx: tx, p: p}, nil
}

type unknownCommitTx struct {
	pgx.Tx
	p     *unknownCommitPool
	wrote bool
}

func (x *unknownCommitTx) mark(sql string) {
	if strings.Contains(sql, "INSERT INTO target_snapshots") {
		x.wrote = true
	}
}
func (x *unknownCommitTx) Exec(ctx context.Context, sql string, a ...any) (pgconn.CommandTag, error) {
	x.mark(sql)
	return x.Tx.Exec(ctx, sql, a...)
}
func (x *unknownCommitTx) Commit(ctx context.Context) error {
	if err := x.Tx.Commit(ctx); err != nil {
		return err
	}
	if x.wrote && x.p.seen.Add(1) == x.p.failAt {
		x.p.fired.Store(true)
		return &pgconn.PgError{Code: "08007", Message: "transaction resolution unknown"}
	}
	return nil
}

func TestMaintenanceRunnerReplayAfterUnknownCommit(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	clean := func() map[string][]string {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		runFullMaintenance(t, db)
		return phaseOutputs(t, db)
	}
	want := clean()

	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	orig := db.pool
	probe := &unknownCommitPool{storagePool: orig, failAt: 2}
	db.pool = probe
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	db.pool = orig
	if err == nil || !probe.fired.Load() || !strings.Contains(err.Error(), "08007") {
		t.Fatalf("expected an unknown-commit failure, got %v (fired=%v)", err, probe.fired.Load())
	}
	// The unit really committed before the error. The runner is requeued and
	// replays it from the cursor, which did not advance.
	runFullMaintenance(t, db)
	comparePhaseOutputs(t, "after replay of a committed unit", want, phaseOutputs(t, db))
}

func installFault(t *testing.T, db *DB, fn, trigger string, drop ...string) {
	t.Helper()
	ctx := context.Background()
	for _, q := range []string{fn, trigger} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, q := range drop {
			_, _ = db.pool.Exec(context.Background(), q)
		}
	})
}

// Inside a maintenance unit chronic must not replay per date on its own: the
// failure reaches the runner. A confirmed rollback steps down the ladder, any
// other error is fatal.
func TestMaintenanceChronicDoesNotFallBackInsideUnit(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	clean := func() map[string][]string {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		runFullMaintenance(t, db)
		return phaseOutputs(t, db)
	}
	want := clean()

	t.Run("confirmed rollback steps down the ladder", func(t *testing.T) {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		if _, err := db.pool.Exec(context.Background(), `create sequence t6_fault_seq`); err != nil {
			t.Fatal(err)
		}
		installFault(t, db, `create or replace function t6_fault() returns trigger language plpgsql as $$ begin
				if new.sub_score = 'chronic_load' and nextval('t6_fault_seq') = 1 then
					raise exception 'injected' using errcode = '40001';
				end if;
				return new;
			end $$`,
			`create trigger t6_fault before insert on target_snapshots for each row execute function t6_fault()`,
			`drop trigger if exists t6_fault on target_snapshots`, `drop function if exists t6_fault()`, `drop sequence if exists t6_fault_seq`)
		before := chronicRangeFallbacks.Load()
		runFullMaintenance(t, db)
		if n := chronicRangeFallbacks.Load() - before; n != 0 {
			t.Fatalf("chronic replayed per date inside the unit %d times", n)
		}
		var calls int
		if err := db.pool.QueryRow(context.Background(), `select last_value from t6_fault_seq`).Scan(&calls); err != nil || calls < 2 {
			t.Fatalf("fault did not fire and retry: %d %v", calls, err)
		}
		comparePhaseOutputs(t, "chronic after ladder retry", want, phaseOutputs(t, db))
	})

	t.Run("other errors are fatal and not masked", func(t *testing.T) {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		installFault(t, db, `create or replace function t6_fatal() returns trigger language plpgsql as $$ begin
				if new.sub_score = 'chronic_load' then raise exception 'injected hard failure'; end if;
				return new;
			end $$`,
			`create trigger t6_fatal before insert on target_snapshots for each row execute function t6_fatal()`,
			`drop trigger if exists t6_fatal on target_snapshots`, `drop function if exists t6_fatal()`)
		before := chronicRangeFallbacks.Load()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "injected hard failure") {
			t.Fatalf("expected the chronic failure to reach the runner, got %v", err)
		}
		if n := chronicRangeFallbacks.Load() - before; n != 0 {
			t.Fatalf("chronic replayed per date inside the unit %d times", n)
		}
	})
}

// A receipt that cannot be stored costs only its own date's receipt, as in the
// per-date maintenance, not the whole chunk's.
func TestMaintenanceDerivedReceiptFailureIsPerDate(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	arm := func(cfg phaseConfig) map[string][]string {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		installFault(t, db, `create or replace function t7_fault() returns trigger language plpgsql as $$ begin
				if new.decision_key = 'history/2024-02-20' then raise exception 'receipt rejected'; end if;
				return new;
			end $$`,
			`create trigger t7_fault before insert on hdbt_decision_inputs for each row execute function t7_fault()`,
			`drop trigger if exists t7_fault on hdbt_decision_inputs`, `drop function if exists t7_fault()`)
		defer cfg.apply()()
		defer func() {
			_, _ = db.pool.Exec(context.Background(), `drop trigger if exists t7_fault on hdbt_decision_inputs`)
			_, _ = db.pool.Exec(context.Background(), `drop function if exists t7_fault()`)
		}()
		runFullMaintenance(t, db)
		return phaseOutputs(t, db)
	}
	want := arm(legacyPhases)
	got := arm(phaseConfig{chunk: 32, derivedRange: true, chronicBatched: true})
	comparePhaseOutputs(t, "receipt failure", want, got)
	have, missing := 0, 0
	for _, r := range got["hdbt_decision_inputs"] {
		switch {
		case strings.Contains(r, `"decision_key": "history/2024-02-20"`):
			missing++
		case strings.Contains(r, `"decision_key": "history/`):
			have++
		}
	}
	if missing != 0 || have < 50 {
		t.Fatalf("receipts: %d for the rejected date, %d for the others", missing, have)
	}
}

// A unit that outlives its deadline is rolled back and retried smaller.
func TestMaintenanceUnitTimeoutStepsDownLadder(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	clean := func() map[string][]string {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		runFullMaintenance(t, db)
		return phaseOutputs(t, db)
	}
	want := clean()

	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	if _, err := db.pool.Exec(context.Background(), `create sequence t8_fault_seq`); err != nil {
		t.Fatal(err)
	}
	installFault(t, db, `create or replace function t8_fault() returns trigger language plpgsql as $$ begin
			if new.sub_score = 'passive_efficiency' and new.date >= '2024-02-10' and nextval('t8_fault_seq') = 1 then
				perform pg_sleep(10);
			end if;
			return new;
		end $$`,
		`create trigger t8_fault before insert on target_snapshots for each row execute function t8_fault()`,
		`drop trigger if exists t8_fault on target_snapshots`, `drop function if exists t8_fault()`, `drop sequence if exists t8_fault_seq`)
	old := maintenanceChunkTimeout
	maintenanceChunkTimeout = 5 * time.Second
	defer func() { maintenanceChunkTimeout = old }()
	started := time.Now()
	runFullMaintenance(t, db)
	if time.Since(started) > 5*time.Minute {
		t.Fatal("run took implausibly long")
	}
	var calls int
	if err := db.pool.QueryRow(context.Background(), `select last_value from t8_fault_seq`).Scan(&calls); err != nil || calls < 2 {
		t.Fatalf("fault did not fire and retry: %d %v", calls, err)
	}
	comparePhaseOutputs(t, "after timeout retry", want, phaseOutputs(t, db))
}

// A deadline in the middle of a chronic write closes the connection; the nested
// savepoint rollback then reports a closed connection. No COMMIT was attempted,
// so the unit rolled back and must step down the ladder.
func TestMaintenanceChronicDeadlineStepsDownLadder(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	want := referenceOutputs(t, from, to)

	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	if _, err := db.pool.Exec(context.Background(), `create sequence t9_fault_seq`); err != nil {
		t.Fatal(err)
	}
	installFault(t, db, `create or replace function t9_fault() returns trigger language plpgsql as $$ begin
			if new.sub_score = 'chronic_load' and new.date >= '2024-02-10' and nextval('t9_fault_seq') = 1 then
				perform pg_sleep(10);
			end if;
			return new;
		end $$`,
		`create trigger t9_fault before insert on target_snapshots for each row execute function t9_fault()`,
		`drop trigger if exists t9_fault on target_snapshots`, `drop function if exists t9_fault()`, `drop sequence if exists t9_fault_seq`)
	old := maintenanceChunkTimeout
	maintenanceChunkTimeout = 5 * time.Second
	defer func() { maintenanceChunkTimeout = old }()
	before := chronicRangeFallbacks.Load()
	runFullMaintenance(t, db)
	if n := chronicRangeFallbacks.Load() - before; n != 0 {
		t.Fatalf("chronic replayed per date inside the unit %d times", n)
	}
	var calls int
	if err := db.pool.QueryRow(context.Background(), `select last_value from t9_fault_seq`).Scan(&calls); err != nil || calls < 2 {
		t.Fatalf("fault did not fire and retry: %d %v", calls, err)
	}
	comparePhaseOutputs(t, "after chronic deadline retry", want, phaseOutputs(t, db))
}

// A deadline that expires during the outer COMMIT leaves the outcome unknown:
// the runner must fail without retrying smaller and without moving the cursor.
func TestMaintenanceDeadlineDuringOuterCommitIsFatal(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	if _, err := db.pool.Exec(context.Background(), `create sequence t10_fault_seq`); err != nil {
		t.Fatal(err)
	}
	installFault(t, db, `create or replace function t10_fault() returns trigger language plpgsql as $$ begin
			if new.sub_score = 'passive_efficiency' and new.date >= '2024-02-10' and nextval('t10_fault_seq') = 1 then
				perform pg_sleep(10);
			end if;
			return null;
		end $$`,
		`create constraint trigger t10_fault after insert on target_snapshots deferrable initially deferred for each row execute function t10_fault()`,
		`drop trigger if exists t10_fault on target_snapshots`, `drop function if exists t10_fault()`, `drop sequence if exists t10_fault_seq`)
	old := maintenanceChunkTimeout
	maintenanceChunkTimeout = 5 * time.Second
	defer func() { maintenanceChunkTimeout = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	if err == nil {
		t.Fatal("a deadline during the outer COMMIT must be fatal")
	}
	var commit *cacheCommitError
	if !errors.As(err, &commit) {
		t.Fatalf("error does not come from the outer COMMIT: %v", err)
	}
	var calls int
	if err := db.pool.QueryRow(context.Background(), `select last_value from t10_fault_seq`).Scan(&calls); err != nil || calls != 1 {
		t.Fatalf("unit was retried after an unknown commit: calls=%d %v", calls, err)
	}
	st, err := db.LoadCacheMaintenance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Phase != "passive" || st.NextDate > "2024-02-10" {
		t.Fatalf("cursor moved past the failed unit: %s %s", st.Phase, st.NextDate)
	}
}

func TestMaintenanceRetryableClassification(t *testing.T) {
	live := context.Background()
	expired, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-expired.Done()
	closed := fmt.Errorf("%w: conn closed", errChronicCommitUnknown)
	if !maintenanceRetryable(live, expired, closed) {
		t.Error("conn closed after a unit deadline, before COMMIT, must be retryable")
	}
	if maintenanceRetryable(live, expired, &cacheCommitError{err: context.DeadlineExceeded}) {
		t.Error("deadline during the outer COMMIT must be fatal")
	}
	if !maintenanceRetryable(live, live, &cacheCommitError{err: &pgconn.PgError{Code: "40001"}}) {
		t.Error("confirmed rollback at COMMIT must be retryable")
	}
	if maintenanceRetryable(live, live, closed) {
		t.Error("an unknown nested outcome without a deadline stays fatal")
	}
	notSent := &safeToRetryErr{safe: true}
	if !maintenanceRetryable(live, expired, &cacheCommitError{err: notSent}) {
		t.Error("deadline before COMMIT was sent (SafeToRetry) must be retryable")
	}
	if maintenanceRetryable(live, expired, &cacheCommitError{err: &safeToRetryErr{safe: false}}) {
		t.Error("deadline after COMMIT was sent must stay fatal")
	}
	if maintenanceRetryable(live, live, &cacheCommitError{err: notSent}) {
		t.Error("without a unit deadline a not-sent COMMIT error is not classified as retryable")
	}
	parentGone, stop := context.WithCancel(context.Background())
	stop()
	if maintenanceRetryable(parentGone, expired, &cacheCommitError{err: notSent}) {
		t.Error("a cancelled caller is never retried")
	}
}

type safeToRetryErr struct{ safe bool }

func (e *safeToRetryErr) Error() string     { return "context deadline exceeded" }
func (e *safeToRetryErr) SafeToRetry() bool { return e.safe }
func (e *safeToRetryErr) Unwrap() error     { return context.DeadlineExceeded }

type observedUnit struct{ from, to string }

// installChronicDoubleTimeout makes the first two attempts that write a chronic
// row sleep past the unit deadline, so the original span and the first smaller
// span both expire and only a third attempt can succeed.
func installChronicDoubleTimeout(t *testing.T, db *DB, seq string) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `create sequence `+seq); err != nil {
		t.Fatal(err)
	}
	installFault(t, db, `create or replace function `+seq+`_f() returns trigger language plpgsql as $$ begin
			if new.sub_score = 'chronic_load' and nextval('`+seq+`') <= 2 then
				perform pg_sleep(10);
			end if;
			return new;
		end $$`,
		`create trigger `+seq+`_t before insert on target_snapshots for each row execute function `+seq+`_f()`,
		`drop trigger if exists `+seq+`_t on target_snapshots`, `drop function if exists `+seq+`_f()`, `drop sequence if exists `+seq)
}

func observeChronicUnits(t *testing.T) *[]observedUnit {
	var seen []observedUnit
	maintenanceUnitObserver = func(phase, from, to string) {
		if phase == "chronic" {
			seen = append(seen, observedUnit{from, to})
		}
	}
	t.Cleanup(func() { maintenanceUnitObserver = nil })
	return &seen
}

func assertLadderSpans(t *testing.T, seen []observedUnit) {
	t.Helper()
	if len(seen) < 4 {
		t.Fatalf("too few chronic attempts: %v", seen)
	}
	first := seen[0].from
	want := []int{32, 8, 1}
	for i, n := range want {
		if seen[i].from != first || daysBetween(seen[i].from, seen[i].to) != n {
			t.Fatalf("attempt %d = %v, want %d dates from %s (all: %v)", i, seen[i], n, first, seen[:4])
		}
	}
	// After the 1-date unit succeeds the phase returns to the normal span,
	// starting exactly one day later.
	next, _ := addDay(first)
	normalEnd, _, _ := maintenanceUnitEnd("chronic", next, "2024-03-31")
	if seen[3].from != next || seen[3].to != normalEnd || daysBetween(seen[3].from, seen[3].to) != maintenancePhaseChunkDates {
		t.Fatalf("4th attempt = %v, want %s..%s", seen[3], next, normalEnd)
	}
}

// Both the original 32-date unit and the 8-date retry expire; only the 1-date
// unit may succeed. The startup runner and the repair loop must both walk the
// whole ladder.
func TestMaintenanceLadderReachesSingleDateAfterRepeatedTimeouts(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	want := referenceOutputs(t, from, to)

	old := maintenanceChunkTimeout
	maintenanceChunkTimeout = 4 * time.Second
	defer func() { maintenanceChunkTimeout = old }()

	t.Run("startup runner", func(t *testing.T) {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		installChronicDoubleTimeout(t, db, "t11_seq")
		seen := observeChronicUnits(t)
		runFullMaintenance(t, db)
		assertLadderSpans(t, *seen)
		comparePhaseOutputs(t, "startup ladder", want, phaseOutputs(t, db))
	})

	t.Run("repair loop", func(t *testing.T) {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		runFullMaintenance(t, db)
		installChronicDoubleTimeout(t, db, "t12_seq")
		// Force chronic rows to be rewritten so the trigger fires.
		if _, err := db.pool.Exec(context.Background(), `DELETE FROM target_snapshots WHERE sub_score = 'chronic_load'`); err != nil {
			t.Fatal(err)
		}
		seen := observeChronicUnits(t)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		today := time.Date(2024, 3, 31, 0, 0, 0, 0, time.UTC)
		if err := db.RepairHistoricalDependencies(ctx, []string{"2024-02-15"}, "Europe/Belgrade", today); err != nil {
			t.Fatal(err)
		}
		assertLadderSpans(t, *seen)
	})
}

// referenceOutputs runs the clean maintenance on its own database. The database
// is released by defer, so a failure inside never leaves the shared fixture locked.
func referenceOutputs(t *testing.T, from, to string) map[string][]string {
	t.Helper()
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	runFullMaintenance(t, db)
	return phaseOutputs(t, db)
}

func TestMaintenanceUnitTimeoutFollowsFinalSpan(t *testing.T) {
	old := maintenanceChunkTimeout
	maintenanceChunkTimeout = 3 * time.Minute
	defer func() { maintenanceChunkTimeout = old }()
	for _, tc := range []struct {
		name, phase, date, through string
		cap                        int
		wantLast                   string
		want                       time.Duration
	}{
		{"full chunk", "chronic", "2024-01-01", "2024-12-31", 0, "2024-02-01", 3 * time.Minute},
		{"capped to 8", "chronic", "2024-01-01", "2024-12-31", 8, "2024-01-08", 3 * time.Minute},
		{"capped to 1", "chronic", "2024-01-01", "2024-12-31", 1, "2024-01-01", 30 * time.Second},
		{"one-date tail", "derived", "2024-12-31", "2024-12-31", 0, "2024-12-31", 30 * time.Second},
		{"two-date tail", "derived", "2024-12-30", "2024-12-31", 0, "2024-12-31", 3 * time.Minute},
		{"cap larger than span", "passive", "2024-12-31", "2024-12-31", 8, "2024-12-31", 30 * time.Second},
		{"sustained 128 dates", "sustained", "2024-03-30", "2024-12-31", 0, "2024-08-04", 3 * time.Minute},
		{"sustained capped to 1", "sustained", "2024-03-30", "2024-12-31", 1, "2024-03-30", 30 * time.Second},
	} {
		last, timeout, err := maintenanceUnitEndCapped(tc.phase, tc.date, tc.through, tc.cap)
		if err != nil || last != tc.wantLast || timeout != tc.want {
			t.Errorf("%s: last=%s timeout=%v err=%v, want %s %v", tc.name, last, timeout, err, tc.wantLast, tc.want)
		}
	}
}

// abortingPool fails the first readiness scoring query with a real 40001, which
// aborts the transaction like a serialization failure does.
type abortingPool struct {
	storagePool
	fired atomic.Bool
	phase func() string
	hit   *string
}

func (p *abortingPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.storagePool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &abortingTx{Tx: tx, p: p}, nil
}

type abortingTx struct {
	pgx.Tx
	p *abortingPool
}

func (x *abortingTx) Query(ctx context.Context, sql string, a ...any) (pgx.Rows, error) {
	if strings.HasSuffix(sql, readinessResultSQL) && x.p.fired.CompareAndSwap(false, true) {
		*x.p.hit = x.p.phase()
		_, err := x.Tx.Exec(ctx, `DO $$ BEGIN RAISE EXCEPTION 'injected' USING ERRCODE = '40001'; END $$`)
		return nil, err
	}
	return x.Tx.Query(ctx, sql, a...)
}

// With decision capture off, derived scoring runs directly in the outer
// transaction. A 40001 there aborts it: the error must reach the runner (ladder
// step-down), not be swallowed by the per-date receipt fallback (25P02).
func TestMaintenanceDerivedAbortedTransactionReachesRunner(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	setCapture := func(t *testing.T, db *DB) {
		if _, err := db.pool.Exec(context.Background(), `UPDATE settings SET value='false' WHERE key=$1`, SettingDecisionCapture); err != nil {
			t.Fatal(err)
		}
	}
	var want map[string][]string
	func() {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		setCapture(t, db)
		runFullMaintenance(t, db)
		want = phaseOutputs(t, db)
	}()

	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	setCapture(t, db)
	lastPhase := ""
	var hitPhase string
	maintenanceUnitObserver = func(phase, from, to string) { lastPhase = phase }
	t.Cleanup(func() { maintenanceUnitObserver = nil })
	orig := db.pool
	probe := &abortingPool{storagePool: orig, phase: func() string { return lastPhase }, hit: &hitPhase}
	db.pool = probe
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	db.pool = orig
	if err != nil {
		t.Fatalf("the runner should have stepped down and finished: %v", err)
	}
	if !probe.fired.Load() || hitPhase != "derived" {
		t.Fatalf("fault fired=%v in phase %q, want derived", probe.fired.Load(), hitPhase)
	}
	comparePhaseOutputs(t, "after aborted derived unit", want, phaseOutputs(t, db))
}

// failingBatchPool raises a real 40P01 on the first statement that matches, which
// aborts the savepoint's work like a deadlock does.
type failingBatchPool struct {
	storagePool
	match func(sql string) bool
	fired atomic.Bool
	phase func() string
	hit   *string
}

func (p *failingBatchPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.storagePool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &failingBatchTx{Tx: tx, p: p}, nil
}

type failingBatchTx struct {
	pgx.Tx
	p *failingBatchPool
}

// Begin wraps the savepoint a nested range writer opens, so its statements are seen too.
func (x *failingBatchTx) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := x.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &failingBatchTx{Tx: tx, p: x.p}, nil
}

func (x *failingBatchTx) fail(ctx context.Context, sql string) error {
	if x.p.match(sql) && x.p.fired.CompareAndSwap(false, true) {
		*x.p.hit = x.p.phase()
		_, err := x.Tx.Exec(ctx, `DO $$ BEGIN RAISE EXCEPTION 'injected' USING ERRCODE = '40P01'; END $$`)
		return err
	}
	return nil
}
func (x *failingBatchTx) Exec(ctx context.Context, sql string, a ...any) (pgconn.CommandTag, error) {
	if err := x.fail(ctx, sql); err != nil {
		return pgconn.CommandTag{}, err
	}
	return x.Tx.Exec(ctx, sql, a...)
}

type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }

func (x *failingBatchTx) QueryRow(ctx context.Context, sql string, a ...any) pgx.Row {
	if err := x.fail(ctx, sql); err != nil {
		return failedRow{err}
	}
	return x.Tx.QueryRow(ctx, sql, a...)
}
func (x *failingBatchTx) Query(ctx context.Context, sql string, a ...any) (pgx.Rows, error) {
	if err := x.fail(ctx, sql); err != nil {
		return nil, err
	}
	return x.Tx.Query(ctx, sql, a...)
}

// A confirmed savepoint rollback of a range writer inside a maintenance unit must
// reach the runner (ladder step-down with a fresh budget), not be replayed per
// date inside the same unit.
func TestMaintenanceRangeWriterRollbackReachesRunner(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	want := referenceOutputs(t, from, to)
	for _, tc := range []struct {
		phase     string
		match     func(string) bool
		fallbacks func() int64
	}{
		{"baseline", func(sql string) bool { return sql == baselineMedianRangeSQL }, baselineRangeFallbacks.Load},
		{"sustained", func(sql string) bool { return strings.Contains(sql, "unnest($9::int[], $10::int[], $11::float8[])") }, sustainedRangeFallbacks.Load},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			db, cleanup := testDB(t)
			defer cleanup()
			seedPhaseChunkFixture(t, db, from, to)
			var spans []observedUnit
			lastPhase := ""
			maintenanceUnitObserver = func(phase, f, l string) {
				lastPhase = phase
				if phase == tc.phase {
					spans = append(spans, observedUnit{f, l})
				}
			}
			t.Cleanup(func() { maintenanceUnitObserver = nil })
			var hit string
			orig := db.pool
			probe := &failingBatchPool{storagePool: orig, match: tc.match, phase: func() string { return lastPhase }, hit: &hit}
			db.pool = probe
			before := tc.fallbacks()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
			db.pool = orig
			if err != nil {
				t.Fatalf("runner should step down and finish: %v", err)
			}
			if !probe.fired.Load() || hit != tc.phase {
				t.Fatalf("fault fired=%v in phase %q, want %s", probe.fired.Load(), hit, tc.phase)
			}
			if n := tc.fallbacks() - before; n != 0 {
				t.Fatalf("range writer replayed per date inside the unit %d times", n)
			}
			if len(spans) < 2 || spans[1].from != spans[0].from || daysBetween(spans[1].from, spans[1].to) >= daysBetween(spans[0].from, spans[0].to) {
				t.Fatalf("unit did not step down: %v", spans)
			}
			comparePhaseOutputs(t, tc.phase+" after step-down", want, phaseOutputs(t, db))
		})
	}
}
