package storage

import (
	"context"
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
