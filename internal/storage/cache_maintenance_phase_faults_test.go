package storage

import (
	"context"
	"errors"
	"fmt"
	"reflect"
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

	t.Run("a failure the per-date replay cannot fix still reaches the runner", func(t *testing.T) {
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
		_ = before // a non-rollback failure replays per date (and fails again there)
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
	deadlock := &pgconn.PgError{Code: "40P01"}
	for name, marker := range map[string]error{
		"chronic unknown": errChronicCommitUnknown, "baseline unknown": errBaselineCommitUnknown,
		"sustained unknown": errSustainedCommitUnknown, "sustained release": errSustainedReleaseFailed,
		"sustained protocol":    errSustainedNeedsSimpleProtocol,
		"publication savepoint": errPublicationSavepointFailed, "journal savepoint": errDecisionJournalSavepointFailed,
		"aggregate savepoint": errAggregateSavepointFailed,
	} {
		wrapped := fmt.Errorf("%w: rollback failed: x (after: %w)", marker, deadlock)
		if maintenanceRetryable(live, live, wrapped) || maintenanceRollbackConfirmed(wrapped) {
			t.Errorf("%s wrapping 40P01 must be fatal", name)
		}
		if !maintenanceRetryable(live, expired, wrapped) {
			t.Errorf("%s after a unit deadline (outer COMMIT never attempted) stays retryable", name)
		}
	}
	for name, code := range map[string]string{"40003": "40003", "08007": "08007"} {
		if maintenanceRollbackConfirmed(&pgconn.PgError{Code: code}) || commitKnownRolledBack(&pgconn.PgError{Code: code}) {
			t.Errorf("%s is not a confirmed rollback", name)
		}
	}
	if !commitKnownRolledBack(&pgconn.PgError{Code: "40001"}) || !commitKnownRolledBack(&pgconn.PgError{Code: "40P01"}) {
		t.Error("40001 and 40P01 are confirmed rollbacks")
	}
	beginFailed := fmt.Errorf("%w: begin savepoint: %w", errChronicCommitUnknown, deadlock)
	if maintenanceRetryable(live, live, beginFailed) {
		t.Error("a failed chronic SAVEPOINT wrapping 40P01 must be fatal")
	}
	if !maintenanceRetryable(live, live, fmt.Errorf("chunk: %w", deadlock)) {
		t.Error("a plain 40P01 is retryable")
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
	// After the 1-date unit succeeds the runner keeps the reduced spans until the
	// end of the interval whose 32-date unit failed: the rest of the 8-date
	// interval one date at a time, the rest of the 32-date interval in 8-date
	// units, and only then the normal span again.
	at := func(i int, want string) observedUnit {
		t.Helper()
		if i >= len(seen) {
			t.Fatalf("attempt %d is missing, want %s; spans seen: %v", i, want, seen)
		}
		return seen[i]
	}
	idx := 3
	day := first
	end8 := seen[1].to
	end32 := seen[0].to
	for {
		day, _ = addDay(day)
		if day > end8 {
			break
		}
		if u := at(idx, "the single date "+day); u.from != day || u.to != day {
			t.Fatalf("attempt %d = %v, want the single date %s (all: %v)", idx, u, day, seen)
		}
		idx++
	}
	for day <= end32 {
		want, _, _ := maintenanceUnitEndCapped("chronic", day, end32, 8)
		if u := at(idx, day+".."+want); u.from != day || u.to != want {
			t.Fatalf("attempt %d = %v, want %s..%s inside the failed interval (all: %v)", idx, u, day, want, seen)
		}
		idx++
		day, _ = addDay(want)
	}
	normalEnd, _, _ := maintenanceUnitEnd("chronic", day, "2024-03-31")
	if u := at(idx, "the normal span "+day+".."+normalEnd); u.from != day || u.to != normalEnd || daysBetween(day, normalEnd) < 2 {
		t.Fatalf("attempt %d = %v, want the normal span %s..%s right after the failed interval", idx, u, day, normalEnd)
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

// With decision capture unavailable (journal relation absent), derived scoring runs directly in the outer
// transaction. A 40001 there aborts it: the error must reach the runner (ladder
// step-down), not be swallowed by the per-date receipt fallback (25P02).
func TestMaintenanceDerivedAbortedTransactionReachesRunner(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	// hideJournal makes capture structurally unavailable; the returned func
	// restores the relation (the schema is shared by later tests, and
	// phaseOutputs reads the journal).
	hideJournal := func(t *testing.T, db *DB) func() {
		if _, err := db.pool.Exec(context.Background(), `ALTER TABLE hdbt_decision_inputs RENAME TO hdbt_decision_inputs_hidden`); err != nil {
			t.Fatal(err)
		}
		restored := false
		restore := func() {
			if restored {
				return
			}
			restored = true
			if _, err := db.pool.Exec(context.Background(), `ALTER TABLE hdbt_decision_inputs_hidden RENAME TO hdbt_decision_inputs`); err != nil {
				t.Error(err)
			}
		}
		// A failure before the explicit restore (t.Fatal in the run) still
		// renames the journal back before the shared fixture is released.
		t.Cleanup(restore)
		return restore
	}
	var want map[string][]string
	func() {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		restore := hideJournal(t, db)
		runFullMaintenance(t, db)
		restore()
		want = phaseOutputs(t, db)
	}()

	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	restore := hideJournal(t, db)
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
	restore()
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
	// release makes the first RELEASE SAVEPOINT (a nested Commit) fail with 40P01.
	release      bool
	wrote        atomic.Bool // a statement touching target_snapshots went through
	releasePhase string      // phase whose chunk RELEASE fails (default sustained)
	code         string      // SQLSTATE of the injected failure (default 40P01)
	// journalRelease makes the first RELEASE of a savepoint opened inside a chunk
	// savepoint (the decision journal's) fail with 40P01 during releasePhase.
	journalRelease bool
	// commitNth fails the Nth depth-1 RELEASE of releasePhase. With commitSynthetic
	// the 40P01 is returned without touching the server, so the savepoint stays
	// open and the unit's transaction remains usable (the case that makes a
	// liveness probe succeed).
	commitNth       int32
	commitSynthetic bool
	commits         atomic.Int32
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
	p     *failingBatchPool
	depth int // 0: the unit's transaction, 1: a range writer's chunk savepoint
}

func (x *failingBatchTx) Commit(ctx context.Context) error {
	if x.depth == 1 && x.p.commitNth > 0 && x.p.phase() == x.releasePhase() && x.p.commits.Add(1) == x.p.commitNth {
		x.p.fired.Store(true)
		*x.p.hit = x.p.phase()
		if x.p.commitSynthetic {
			return &pgconn.PgError{Code: "40P01", Message: "injected release failure"}
		}
		_, err := x.Tx.Exec(ctx, `DO $$ BEGIN RAISE EXCEPTION 'injected' USING ERRCODE = '40P01'; END $$`)
		return err
	}
	if x.depth == 2 && x.p.journalRelease && x.p.phase() == x.releasePhase() && x.p.fired.CompareAndSwap(false, true) {
		*x.p.hit = x.p.phase()
		_, err := x.Tx.Exec(ctx, `DO $$ BEGIN RAISE EXCEPTION 'injected' USING ERRCODE = '40P01'; END $$`)
		return err
	}
	if x.depth == 1 && x.p.release && (x.p.releasePhase != "chronic" || x.p.wrote.Load()) && x.p.phase() == x.releasePhase() && x.p.fired.CompareAndSwap(false, true) {
		*x.p.hit = x.p.phase()
		_, err := x.Tx.Exec(ctx, `DO $$ BEGIN RAISE EXCEPTION 'injected' USING ERRCODE = '40P01'; END $$`)
		return err
	}
	return x.Tx.Commit(ctx)
}

// Begin wraps the savepoint a nested range writer opens, so its statements are seen too.
func (x *failingBatchTx) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := x.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &failingBatchTx{Tx: tx, p: x.p, depth: x.depth + 1}, nil
}

func (x *failingBatchTx) releasePhase() string {
	if x.p.releasePhase == "" {
		return "sustained"
	}
	return x.p.releasePhase
}

// SendBatch is how range writers write rows; count it as a write.
func (x *failingBatchTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	x.p.wrote.Store(true)
	return x.Tx.SendBatch(ctx, b)
}

func (x *failingBatchTx) fail(ctx context.Context, sql string) error {
	if sql == chronicRangeTargetUpsertSQL || sql == chronicRangeBaselineUpsertSQL {
		x.p.wrote.Store(true)
	}
	if x.p.match(sql) && x.p.fired.CompareAndSwap(false, true) {
		*x.p.hit = x.p.phase()
		code := x.p.code
		if code == "" {
			code = "40P01"
		}
		_, err := x.Tx.Exec(ctx, `DO $$ BEGIN RAISE EXCEPTION 'injected' USING ERRCODE = '`+code+`'; END $$`)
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

func TestMaintenanceLadderHoldsReducedSpanUntilIntervalEnd(t *testing.T) {
	for _, phase := range []string{"chronic", "sustained"} {
		var l maintenanceLadder
		if l.capFor(phase, "2024-01-01") != 0 {
			t.Fatal("no cap before a failure")
		}
		l.stepDown(phase, 8, "2024-01-28") // interval 2024-01-01..2024-01-28
		if l.capFor(phase, "2024-01-01") != 8 || l.capFor(phase, "2024-01-21") != 8 {
			t.Fatalf("%s: cap must hold inside the failed interval", phase)
		}
		l.stepDown(phase, 1, "2024-01-08") // an 8-date unit failed inside it
		if l.capFor(phase, "2024-01-05") != 1 || l.capFor(phase, "2024-01-09") != 8 {
			t.Fatalf("%s: nested frames", phase)
		}
		if l.capFor("other", "2024-01-09") != 0 {
			t.Fatalf("%s: frames belong to their phase", phase)
		}
		if l.capFor(phase, "2024-01-29") != 0 {
			t.Fatalf("%s: full span again right after the interval", phase)
		}
	}
}

// A failed RELEASE SAVEPOINT of a nested range writer that wraps 40P01 is not a
// confirmed rollback of the unit: one attempt, a fatal error, cursor unchanged.
func TestMaintenanceFailedReleaseWrappingDeadlockIsFatal(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	var spans []observedUnit
	lastPhase := ""
	maintenanceUnitObserver = func(phase, f, l string) {
		lastPhase = phase
		if phase == "sustained" {
			spans = append(spans, observedUnit{f, l})
		}
	}
	t.Cleanup(func() { maintenanceUnitObserver = nil })
	var hit string
	orig := db.pool
	probe := &failingBatchPool{storagePool: orig, phase: func() string { return lastPhase }, hit: &hit,
		match: func(string) bool { return false }, release: true}
	db.pool = probe
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	db.pool = orig
	var pgErr *pgconn.PgError
	if err == nil || !errors.Is(err, errSustainedReleaseFailed) || !errors.As(err, &pgErr) || pgErr.Code != "40P01" {
		t.Fatalf("want a fatal release failure wrapping 40P01, got %v", err)
	}
	if len(spans) != 1 {
		t.Fatalf("attempted sustained units: %v, want exactly one", spans)
	}
	st, lerr := db.LoadCacheMaintenance(context.Background())
	if lerr != nil {
		t.Fatal(lerr)
	}
	if st.Phase != "sustained" || st.NextDate != spans[0].from {
		t.Fatalf("cursor moved: %s %s, unit started at %s", st.Phase, st.NextDate, spans[0].from)
	}
}

// Dbt publishes some dates of a chunk with a result that differs from the
// evaluator's. Each date must get the answer it would have had alone: the
// published value where published, the evaluator elsewhere, whatever the chunk.
func TestMaintenanceDerivedPartialPublicationMatchesPerDate(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	today := time.Date(2024, 3, 31, 0, 0, 0, 0, time.UTC)
	arm := func(cfg phaseConfig) map[string][]string {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		restore := legacyPhases.apply()
		runFullMaintenance(t, db)
		restore()
		for _, q := range []string{
			`UPDATE hdbt_state SET shadow_enabled = true`,
			`INSERT INTO hdbt_decision_results(metric,decision_key,input_hash,formula_version,result)
			 SELECT metric, decision_key, input_hash, formula_version,
			        jsonb_set(jsonb_set(result,'{RawScore}','77'),'{DisplayScore}','77')
			   FROM hdbt_decision_inputs
			  WHERE metric='readiness' AND decision_key LIKE 'history/2024-%'
			    AND ((decision_key >= 'history/2024-02-10' AND decision_key <= 'history/2024-02-20')
			      OR (decision_key >= 'history/2024-03-01' AND substring(decision_key,length(decision_key)-1)::int % 3 = 0))`,
		} {
			if _, err := db.pool.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		// A malformed publication (non-integer RawScore) and one without
		// Confidence sit between valid published neighbours, on populated dates.
		for _, q := range []string{
			`UPDATE hdbt_decision_results SET result = jsonb_set(result,'{RawScore}','"x"')
			  WHERE metric='readiness' AND decision_key='history/2024-02-18'`,
			`UPDATE hdbt_decision_results SET result = result - 'Confidence'
			  WHERE metric='readiness' AND decision_key='history/2024-03-06'`,
		} {
			tag, err := db.pool.Exec(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			if tag.RowsAffected() != 1 {
				t.Fatalf("fault injection touched %d rows: %s", tag.RowsAffected(), q)
			}
		}
		if _, err := db.pool.Exec(ctx, `UPDATE daily_scores SET readiness = NULL, score_version = NULL WHERE date >= '2024-01-01'`); err != nil {
			t.Fatal(err)
		}
		defer cfg.apply()()
		if err := db.RepairHistoricalDependencies(ctx, []string{"2024-02-01"}, "Europe/Belgrade", today); err != nil {
			t.Fatal(err)
		}
		return phaseOutputs(t, db)
	}
	want := arm(legacyPhases)
	published, evaluated := 0, 0
	for _, r := range want["daily_scores"] {
		switch {
		case strings.Contains(r, `"readiness": 77,`):
			published++
		case strings.Contains(r, `"readiness": `) && !strings.Contains(r, `"readiness": null`):
			evaluated++
		}
	}
	// Formula 5 scores fewer dates of this short fixture than the day averages did, and formula 9 moved
	// the scores that happened to be 77.
	if published < 2 || evaluated < 10 {
		t.Fatalf("fixture does not mix published (%d) and evaluated (%d) dates", published, evaluated)
	}
	for _, chunk := range []int{8, 32} {
		got := arm(phaseConfig{chunk: chunk, derivedRange: true, chronicBatched: true})
		comparePhaseOutputs(t, fmt.Sprintf("partial publication chunk=%d", chunk), want, got)
	}
}

// A rejected optional decision receipt inside a chronic chunk is not a rollback
// of the unit: the chunk replays per date, writes every snapshot and skips only
// that receipt, so maintenance completes with the output of a per-date run.
func TestMaintenanceChronicReceiptFailureCompletes(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	arm := func(cfg phaseConfig) (map[string][]string, CacheMaintenanceState) {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		installFault(t, db, `create or replace function t13_fault() returns trigger language plpgsql as $$ begin
				if new.metric = 'chip_features' and new.decision_key like '2024-02-12/%' then raise exception 'injected capture failure'; end if;
				return new;
			end $$`,
			`create trigger t13_fault before insert on hdbt_decision_inputs for each row execute function t13_fault()`,
			`drop trigger if exists t13_fault on hdbt_decision_inputs`, `drop function if exists t13_fault()`)
		defer cfg.apply()()
		defer func() {
			_, _ = db.pool.Exec(context.Background(), `drop trigger if exists t13_fault on hdbt_decision_inputs`)
			_, _ = db.pool.Exec(context.Background(), `drop function if exists t13_fault()`)
		}()
		runFullMaintenance(t, db)
		st, err := db.LoadCacheMaintenance(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return phaseOutputs(t, db), st
	}
	want, _ := arm(legacyPhases)
	before := chronicRangeFallbacks.Load()
	got, st := arm(phaseConfig{chunk: 32, derivedRange: true, chronicBatched: true})
	if st.NextDate != "" {
		t.Fatalf("cursor did not reach the end: %s %s", st.Phase, st.NextDate)
	}
	if chronicRangeFallbacks.Load() == before {
		t.Fatal("the capture failure did not exercise the per-date replay")
	}
	comparePhaseOutputs(t, "chronic receipt failure", want, got)
}

// A confirmed rollback in the publication lookup of a derived unit must reach the
// runner (step down with a fresh budget), not be absorbed by the per-date
// malformed-publication fallback.
func TestMaintenanceDerivedPublicationLookupRollbackReachesRunner(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	want := referenceOutputs(t, from, to)
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	var spans []observedUnit
	lastPhase := ""
	maintenanceUnitObserver = func(phase, f, l string) {
		lastPhase = phase
		if phase == "derived" {
			spans = append(spans, observedUnit{f, l})
		}
	}
	t.Cleanup(func() { maintenanceUnitObserver = nil })
	var hit string
	orig := db.pool
	probe := &failingBatchPool{storagePool: orig, phase: func() string { return lastPhase }, hit: &hit, code: "40001",
		match: func(sql string) bool {
			return strings.Contains(sql, "join hdbt_decision_results r on r.metric='readiness'")
		}}
	db.pool = probe
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	db.pool = orig
	if err != nil {
		t.Fatalf("runner should step down and finish: %v", err)
	}
	if !probe.fired.Load() || hit != "derived" {
		t.Fatalf("fault fired=%v in phase %q, want derived", probe.fired.Load(), hit)
	}
	if len(spans) < 2 || spans[1].from != spans[0].from || daysBetween(spans[1].from, spans[1].to) >= daysBetween(spans[0].from, spans[0].to) {
		t.Fatalf("derived unit did not step down: %v", spans)
	}
	comparePhaseOutputs(t, "derived after lookup rollback", want, phaseOutputs(t, db))
}

// A failed RELEASE SAVEPOINT of the chronic chunk is fatal and never replayed.
func TestMaintenanceChronicFailedReleaseIsFatalWithoutReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	var spans []observedUnit
	lastPhase := ""
	maintenanceUnitObserver = func(phase, f, l string) {
		lastPhase = phase
		if phase == "chronic" {
			spans = append(spans, observedUnit{f, l})
		}
	}
	t.Cleanup(func() { maintenanceUnitObserver = nil })
	var hit string
	orig := db.pool
	probe := &failingBatchPool{storagePool: orig, phase: func() string { return lastPhase }, hit: &hit,
		match: func(string) bool { return false }, release: true, releasePhase: "chronic"}
	db.pool = probe
	before := chronicRangeFallbacks.Load()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	db.pool = orig
	var pgErr *pgconn.PgError
	if err == nil || !errors.Is(err, errChronicCommitUnknown) || !errors.As(err, &pgErr) || pgErr.Code != "40P01" {
		t.Fatalf("want a fatal release failure wrapping 40P01, got %v", err)
	}
	if len(spans) != 1 || chronicRangeFallbacks.Load() != before {
		t.Fatalf("attempts %v, fallbacks %d: a failed release must not be retried or replayed", spans, chronicRangeFallbacks.Load()-before)
	}
}

func TestPublicationLookupErrorClassification(t *testing.T) {
	live := context.Background()
	for _, tc := range []struct {
		name      string
		err       error
		malformed bool
		fatal     bool
	}{
		{"invalid text representation", &pgconn.PgError{Code: "22P02"}, true, false},
		{"numeric out of range", &pgconn.PgError{Code: "22003"}, true, false},
		{"decode", &publicationDecodeError{errors.New("cannot scan NULL")}, true, false},
		{"insufficient privilege", &pgconn.PgError{Code: "42501"}, false, false},
		{"deadlock", &pgconn.PgError{Code: "40P01"}, false, true},
		{"savepoint marker", fmt.Errorf("%w: release: %w", errPublicationSavepointFailed, &pgconn.PgError{Code: "40P01"}), false, true},
	} {
		if got := publicationMalformed(tc.err); got != tc.malformed {
			t.Errorf("%s: malformed = %v, want %v", tc.name, got, tc.malformed)
		}
		// Inside a unit a confirmed rollback is fatal; on a pooled connection only
		// a marker or a spent context is.
		unit := &DB{pool: &cacheTransaction{ctx: markMaintenanceUnit(live)}}
		if got := unit.publicationLookupFatal(live, tc.err); got != tc.fatal {
			t.Errorf("%s: unit fatal = %v, want %v", tc.name, got, tc.fatal)
		}
		pooled := &DB{}
		wantPooled := tc.fatal && !maintenanceRollbackConfirmed(tc.err)
		if got := pooled.publicationLookupFatal(live, tc.err); got != wantPooled {
			t.Errorf("%s: pooled fatal = %v, want %v", tc.name, got, wantPooled)
		}
	}
	cancelled, stop := context.WithCancel(live)
	stop()
	if !(&DB{}).publicationLookupFatal(cancelled, &pgconn.PgError{Code: "40001"}) {
		t.Error("a spent context must propagate on a pooled read")
	}
	wrapped := fmt.Errorf("%w: release: %w", errPublicationSavepointFailed, &pgconn.PgError{Code: "40P01"})
	if maintenanceRetryable(live, live, wrapped) {
		t.Error("a failed publication savepoint wrapping 40P01 must be fatal")
	}
}

// An operational lookup error (a missing privilege) is not a malformed
// publication: it reaches the runner, no local score is written and the cursor
// stays where the unit started.
func TestMaintenancePublicationLookupOperationalErrorIsFatal(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	var spans []observedUnit
	lastPhase := ""
	maintenanceUnitObserver = func(phase, f, l string) {
		lastPhase = phase
		if phase == "derived" {
			spans = append(spans, observedUnit{f, l})
		}
	}
	t.Cleanup(func() { maintenanceUnitObserver = nil })
	var hit string
	orig := db.pool
	probe := &failingBatchPool{storagePool: orig, phase: func() string { return lastPhase }, hit: &hit, code: "42501",
		match: func(sql string) bool {
			return strings.Contains(sql, "join hdbt_decision_results r on r.metric='readiness'")
		}}
	db.pool = probe
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	db.pool = orig
	var pgErr *pgconn.PgError
	if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("want the 42501 lookup error at the runner, got %v", err)
	}
	if len(spans) != 1 {
		t.Fatalf("derived units attempted: %v, want exactly one", spans)
	}
	st, lerr := db.LoadCacheMaintenance(context.Background())
	if lerr != nil {
		t.Fatal(lerr)
	}
	if st.Phase != "derived" || st.NextDate != spans[0].from {
		t.Fatalf("cursor moved: %s %s, unit started at %s", st.Phase, st.NextDate, spans[0].from)
	}
	var scored int
	if err := db.pool.QueryRow(context.Background(), `select count(*) from daily_scores where readiness is not null and score_version = $1`, ScoreVersion).Scan(&scored); err != nil {
		t.Fatal(err)
	}
	if scored != 0 {
		t.Fatalf("%d local scores were written after the lookup failed", scored)
	}
}

// A failed RELEASE SAVEPOINT of the publication lookup wrapping 40P01 is fatal:
// one attempt, no retry, cursor unchanged.
func TestMaintenancePublicationSavepointReleaseFailureIsFatal(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	var spans []observedUnit
	lastPhase := ""
	maintenanceUnitObserver = func(phase, f, l string) {
		lastPhase = phase
		if phase == "derived" {
			spans = append(spans, observedUnit{f, l})
		}
	}
	t.Cleanup(func() { maintenanceUnitObserver = nil })
	var hit string
	orig := db.pool
	probe := &failingBatchPool{storagePool: orig, phase: func() string { return lastPhase }, hit: &hit,
		match: func(string) bool { return false }, release: true, releasePhase: "derived"}
	db.pool = probe
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	db.pool = orig
	var pgErr *pgconn.PgError
	if err == nil || !errors.Is(err, errPublicationSavepointFailed) || !errors.As(err, &pgErr) || pgErr.Code != "40P01" {
		t.Fatalf("want a fatal publication savepoint failure wrapping 40P01, got %v", err)
	}
	if len(spans) != 1 {
		t.Fatalf("derived units attempted: %v, want exactly one", spans)
	}
	st, lerr := db.LoadCacheMaintenance(context.Background())
	if lerr != nil {
		t.Fatal(lerr)
	}
	if st.Phase != "derived" || st.NextDate != spans[0].from {
		t.Fatalf("cursor moved: %s %s, unit started at %s", st.Phase, st.NextDate, spans[0].from)
	}
}

// A failed RELEASE of the decision journal's savepoint with strict capture on is
// fatal: one attempt, no retry or per-date replay, cursor unchanged.
func TestMaintenanceDecisionJournalReleaseFailureIsFatal(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	var capture bool
	if err := db.pool.QueryRow(context.Background(), decisionCaptureProbeSQL).Scan(&capture); err != nil || !capture {
		t.Fatalf("strict capture must be available: %v %v", capture, err)
	}
	var spans []observedUnit
	lastPhase := ""
	maintenanceUnitObserver = func(phase, f, l string) {
		lastPhase = phase
		if phase == "chronic" {
			spans = append(spans, observedUnit{f, l})
		}
	}
	t.Cleanup(func() { maintenanceUnitObserver = nil })
	var hit string
	orig := db.pool
	probe := &failingBatchPool{storagePool: orig, phase: func() string { return lastPhase }, hit: &hit,
		match: func(string) bool { return false }, journalRelease: true, releasePhase: "chronic"}
	db.pool = probe
	before := chronicRangeFallbacks.Load()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	db.pool = orig
	var pgErr *pgconn.PgError
	if err == nil || !errors.Is(err, errDecisionJournalSavepointFailed) || !errors.As(err, &pgErr) || pgErr.Code != "40P01" {
		t.Fatalf("want a fatal journal savepoint failure wrapping 40P01, got %v", err)
	}
	if hit != "chronic" {
		t.Fatalf("fault fired in %q, want chronic", hit)
	}
	if len(spans) != 1 || chronicRangeFallbacks.Load() != before {
		t.Fatalf("attempts %v, fallbacks %d: must not be retried or replayed", spans, chronicRangeFallbacks.Load()-before)
	}
	st, lerr := db.LoadCacheMaintenance(context.Background())
	if lerr != nil {
		t.Fatal(lerr)
	}
	if st.Phase != "chronic" || st.NextDate != spans[0].from {
		t.Fatalf("cursor moved: %s %s, unit started at %s", st.Phase, st.NextDate, spans[0].from)
	}
}

// rollbackLookupPool fails the optional publication lookup with a confirmed
// rollback on its first statement, as a live pooled read can see it.
type rollbackLookupPool struct {
	storagePool
	fired atomic.Bool
}

func (p *rollbackLookupPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "join hdbt_decision_results r on r.metric='readiness'") && p.fired.CompareAndSwap(false, true) {
		return nil, &pgconn.PgError{Code: "40001", Message: "injected serialization failure"}
	}
	return p.storagePool.Query(ctx, sql, args...)
}

// A live read on a pooled connection is not a maintenance unit: a 40001 from the
// optional publication lookup has already rolled back that statement, so the read
// falls back to the local evaluator and returns its score.
func TestLiveReadinessReadFallsBackOnLookupRollback(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	inputs := []readinessScoreInput{{Date: "2026-01-18"}, {Date: "2026-01-19"}}
	want, err := db.readReadinessScores(ctx, "history", inputs)
	if err != nil || len(want) != 2 {
		t.Fatalf("baseline %v: %v", want, err)
	}
	orig := db.pool
	probe := &rollbackLookupPool{storagePool: orig}
	db.pool = probe
	got, err := db.readReadinessScores(ctx, "history", inputs)
	db.pool = orig
	if err != nil {
		t.Fatalf("a pooled live read must fall back, got %v", err)
	}
	if !probe.fired.Load() {
		t.Fatal("the injected 40001 never fired")
	}
	if len(got) != len(want) {
		t.Fatalf("scores %v, want %v", got, want)
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("score %d = %v, want local %v", i, got[i], want[i])
		}
	}
}
