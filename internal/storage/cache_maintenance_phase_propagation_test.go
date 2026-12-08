package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// scriptedSavepointTx wraps a real transaction whose savepoints can be told to
// fail their query and their ROLLBACK TO SAVEPOINT, per savepoint number.
type scriptedSavepointTx struct {
	pgx.Tx
	begins      int
	queryErr    func(n int) error
	rollbackErr func(n int) error
}

func (x *scriptedSavepointTx) Begin(ctx context.Context) (pgx.Tx, error) {
	sp, err := x.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	x.begins++
	return &scriptedSavepoint{Tx: sp, parent: x, n: x.begins}, nil
}

type scriptedSavepoint struct {
	pgx.Tx
	parent *scriptedSavepointTx
	n      int
}

func (s *scriptedSavepoint) Query(ctx context.Context, sql string, a ...any) (pgx.Rows, error) {
	if s.parent.queryErr != nil {
		if err := s.parent.queryErr(s.n); err != nil {
			return nil, err
		}
	}
	return s.Tx.Query(ctx, sql, a...)
}

func (s *scriptedSavepoint) Rollback(ctx context.Context) error {
	_ = s.Tx.Rollback(ctx)
	if s.parent.rollbackErr != nil {
		return s.parent.rollbackErr(s.n)
	}
	return nil
}

func scriptedUnit(t *testing.T, db *DB, x *scriptedSavepointTx) *DB {
	t.Helper()
	tx, err := db.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	x.Tx = tx
	return &DB{pool: &cacheTransaction{Tx: x, ctx: markMaintenanceUnit(context.Background())}}
}

func TestMaintenanceMustPropagate(t *testing.T) {
	live := context.Background()
	spent, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"nil", live, nil, false},
		{"plain", live, errors.New("boom"), false},
		{"no rows", live, pgx.ErrNoRows, false},
		{"malformed", live, &pgconn.PgError{Code: "22P02"}, false},
		{"deadlock", live, &pgconn.PgError{Code: "40P01"}, true},
		{"serialization", live, &pgconn.PgError{Code: "40001"}, true},
		{"commit rollback", live, pgx.ErrTxCommitRollback, true},
		{"deadline in chain", live, fmt.Errorf("x: %w", context.DeadlineExceeded), true},
		{"spent ctx", spent, errors.New("boom"), true},
		{"nil ctx, plain", nil, errors.New("boom"), false},
		{"no rows + marker", live, fmt.Errorf("%w: rollback failed: x (after: %w)", errPublicationSavepointFailed, pgx.ErrNoRows), true},
		{"decode + marker", live, fmt.Errorf("%w: rollback failed: x (after: %w)", errPublicationSavepointFailed, &publicationDecodeError{errors.New("null")}), true},
		{"journal marker", live, fmt.Errorf("%w: release: x", errDecisionJournalSavepointFailed), true},
	} {
		if got := maintenanceMustPropagate(tc.ctx, tc.err); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	marked := fmt.Errorf("%w: rollback failed: x (after: %w)", errPublicationSavepointFailed, &publicationDecodeError{errors.New("null")})
	if publicationMalformed(marked) {
		t.Error("a decode error combined with a savepoint failure must not read as malformed")
	}
}

// (b) A failed ROLLBACK TO SAVEPOINT after the lookup's ErrNoRows (or 42P01) is a
// fatal savepoint failure, not a publication miss.
func TestPublicationMissTranslationYieldsToSavepointFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("needs a database")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	for name, lookupErr := range map[string]error{
		"no rows": pgx.ErrNoRows, "missing relation": &pgconn.PgError{Code: "42P01"},
	} {
		t.Run(name, func(t *testing.T) {
			x := &scriptedSavepointTx{rollbackErr: func(int) error { return errors.New("conn closed") }}
			unit := scriptedUnit(t, db, x)
			_, found, err := withPublishedDecision(context.Background(), unit, func(*DB) (bool, bool, error) { return false, false, lookupErr })
			if err == nil || !errors.Is(err, errPublicationSavepointFailed) || found {
				t.Fatalf("want a fatal savepoint failure, got found=%v err=%v", found, err)
			}
			if x.begins != 1 {
				t.Fatalf("savepoints opened: %d, want exactly one attempt", x.begins)
			}
		})
	}
	// Control: with a clean rollback the same error is a plain miss.
	x := &scriptedSavepointTx{}
	unit := scriptedUnit(t, db, x)
	if _, found, err := withPublishedDecision(context.Background(), unit, func(*DB) (bool, bool, error) { return false, false, pgx.ErrNoRows }); err != nil || found {
		t.Fatalf("a clean miss must stay a miss: found=%v err=%v", found, err)
	}
}

// (c) A decode or class-22 failure combined with a failed rollback is fatal at
// the batch lookup and at each single-date lookup; neither falls back.
func TestPublicationMalformedYieldsToSavepointFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("needs a database")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	payload := []byte(`[{"Date":"2024-01-01"},{"Date":"2024-01-02"}]`)
	t.Run("batch lookup", func(t *testing.T) {
		x := &scriptedSavepointTx{
			queryErr:    func(int) error { return &publicationDecodeError{errors.New("cannot scan NULL")} },
			rollbackErr: func(int) error { return errors.New("conn closed") },
		}
		unit := scriptedUnit(t, db, x)
		_, err := unit.publishedReadinessScoresByDate(context.Background(), "history", payload, legacyReadinessFormula)
		if err == nil || !errors.Is(err, errPublicationSavepointFailed) {
			t.Fatalf("want a fatal savepoint failure, got %v", err)
		}
		if x.begins != 1 {
			t.Fatalf("lookups: %d, want exactly one (no per-date fallback)", x.begins)
		}
	})
	t.Run("single-date lookup", func(t *testing.T) {
		x := &scriptedSavepointTx{
			queryErr: func(int) error { return &pgconn.PgError{Code: "22P02"} },
			rollbackErr: func(n int) error {
				if n == 1 {
					return nil // the batch failed cleanly: fall back per date
				}
				return errors.New("conn closed")
			},
		}
		unit := scriptedUnit(t, db, x)
		_, err := unit.publishedReadinessScoresByDate(context.Background(), "history", payload, legacyReadinessFormula)
		if err == nil || !errors.Is(err, errPublicationSavepointFailed) {
			t.Fatalf("want a fatal savepoint failure, got %v", err)
		}
		if x.begins != 2 {
			t.Fatalf("lookups: %d, want the batch plus the first date only", x.begins)
		}
	})
	t.Run("clean malformed still falls back", func(t *testing.T) {
		x := &scriptedSavepointTx{queryErr: func(int) error { return &pgconn.PgError{Code: "22P02"} }}
		unit := scriptedUnit(t, db, x)
		hits, err := unit.publishedReadinessScoresByDate(context.Background(), "history", payload, legacyReadinessFormula)
		if err != nil || len(hits) != 0 {
			t.Fatalf("a cleanly rolled-back malformed lookup answers no result: %v %v", hits, err)
		}
		if x.begins != 3 {
			t.Fatalf("lookups: %d, want batch + 2 dates", x.begins)
		}
	})
}

// (d) A fatal journal savepoint error must reach the runner before the liveness
// probe and the per-date replay. The release failure is synthetic, so the unit's
// transaction stays usable and the SELECT 1 probe would succeed.
func TestMaintenanceFatalJournalErrorSkipsProbeAndReplay(t *testing.T) {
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
	// Depth-1 savepoints in the derived phase: 1 is the publication lookup, 2 the
	// journal around the evaluation of the misses.
	probe := &failingBatchPool{storagePool: orig, phase: func() string { return lastPhase }, hit: &hit,
		match: func(string) bool { return false }, releasePhase: "derived", commitNth: 2, commitSynthetic: true}
	db.pool = probe
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	db.pool = orig
	var pgErr *pgconn.PgError
	if err == nil || !errors.Is(err, errDecisionJournalSavepointFailed) || !errors.As(err, &pgErr) || pgErr.Code != "40P01" {
		t.Fatalf("want the journal savepoint marker at the runner, got %v", err)
	}
	if hit != "derived" || len(spans) != 1 {
		t.Fatalf("fault in %q, derived units attempted: %v, want exactly one", hit, spans)
	}
	st, lerr := db.LoadCacheMaintenance(context.Background())
	if lerr != nil {
		t.Fatal(lerr)
	}
	if st.Phase != "derived" || st.NextDate != spans[0].from {
		t.Fatalf("cursor moved: %s %s, unit started at %s", st.Phase, st.NextDate, spans[0].from)
	}
}

// A deadlock during the historical Energy config lookup (settings) inside a unit
// must reach the runner and step the unit down, not be replaced by default
// settings that leave the transaction aborted (25P02 on the next statement).
// The final output equals a clean run.
func TestMaintenanceEnergyConfigLookupDeadlockStepsDown(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	want := referenceOutputs(t, from, to)
	for _, arm := range []struct{ name, fragment string }{
		// The Energy repair's own config query.
		{"energy config query", "FROM settings WHERE key = ANY"},
		// Any settings read of the derived phase, whichever helper issues it
		// (GetSetting, the timezone readers): swallowed errors are recorded and
		// surfaced by the unit runner.
		{"any settings read", "FROM settings WHERE key"},
	} {
		t.Run(arm.name, func(t *testing.T) {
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
				match: func(sql string) bool { return lastPhase == "derived" && strings.Contains(sql, arm.fragment) }}
			db.pool = probe
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
			db.pool = orig
			if err != nil {
				t.Fatalf("the runner should step down and finish: %v", err)
			}
			if hit != "derived" {
				t.Fatalf("fault fired in %q, want derived", hit)
			}
			if len(spans) < 2 || spans[1].from != spans[0].from {
				t.Fatalf("derived units %v: the failed unit must be retried from its own start", spans)
			}
			comparePhaseOutputs(t, "after a deadlock in a settings read", want, phaseOutputs(t, db))
		})
	}
}

// A deadlock while a unit preloads the source-epoch catalogue is returned, so the
// unit steps down; the output equals a clean run (no per-date fallback inside an
// aborted transaction).
func TestMaintenanceEpochPreloadDeadlockStepsDown(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	want := referenceOutputs(t, from, to)
	db, cleanup := testDB(t)
	defer cleanup()
	seedPhaseChunkFixture(t, db, from, to)
	var units []observedUnit
	var phases []string
	lastPhase := ""
	maintenanceUnitObserver = func(phase, f, l string) {
		lastPhase = phase
		units = append(units, observedUnit{f, l})
		phases = append(phases, phase)
	}
	t.Cleanup(func() { maintenanceUnitObserver = nil })
	var hit string
	orig := db.pool
	probe := &failingBatchPool{storagePool: orig, phase: func() string { return lastPhase }, hit: &hit,
		match: func(sql string) bool {
			return strings.Contains(sql, "FROM source_epochs") && strings.Contains(sql, "confirmed = TRUE") && !strings.Contains(sql, "LIMIT 1")
		}}
	db.pool = probe
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	db.pool = orig
	if err != nil {
		t.Fatalf("the runner should step down and finish: %v", err)
	}
	if hit == "" {
		t.Fatal("the epoch preload fault never fired")
	}
	retried := false
	for i := 1; i < len(units); i++ {
		if phases[i] == hit && phases[i-1] == hit && units[i].from == units[i-1].from {
			retried = true
		}
	}
	if !retried {
		t.Fatalf("units %v %v: the %s unit must be retried from its own start", phases, units, hit)
	}
	comparePhaseOutputs(t, "after a deadlock in the epoch preload", want, phaseOutputs(t, db))
}

// Inside a maintenance unit the first failed date ends the chunk (the outer
// transaction discards everything); outside a unit the writer still attempts the
// remaining dates and reports the first error.
func TestMaintenanceWriterStopsAtFirstDateError(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	injected := errors.New("injected date failure")
	t.Cleanup(func() { recoveryStabilityRowHook = nil; maintenanceUnitObserver = nil })

	t.Run("outside a unit every date is attempted", func(t *testing.T) {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		var attempted []string
		recoveryStabilityRowHook = func(date string) error {
			attempted = append(attempted, date)
			if len(attempted) == 1 {
				return injected
			}
			return nil
		}
		epochs, err := db.loadSourceEpochRunCache()
		if err != nil {
			t.Fatal(err)
		}
		written, err := db.backfillRecoveryStabilitySnapshotsForMaintenance("2024-02-01", "2024-02-05", "", "", epochs, false)
		if !errors.Is(err, injected) || len(attempted) != 5 || written != 4 {
			t.Fatalf("written=%d attempted=%v err=%v, want 4 written, 5 attempted and the first error", written, attempted, err)
		}
	})

	t.Run("inside a unit the first error stops the chunk", func(t *testing.T) {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		var attempted []string
		var unit observedUnit
		lastPhase := ""
		maintenanceUnitObserver = func(phase, f, l string) {
			lastPhase = phase
			if phase == "recovery" && unit.from == "" {
				unit = observedUnit{f, l}
			}
		}
		recoveryStabilityRowHook = func(date string) error {
			if lastPhase != "recovery" {
				return nil
			}
			attempted = append(attempted, date)
			if len(attempted) == 1 {
				return injected
			}
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
		if !errors.Is(err, injected) {
			t.Fatalf("want the injected failure at the runner, got %v", err)
		}
		if len(attempted) != 1 {
			t.Fatalf("dates attempted after the first failure: %v, want exactly one", attempted)
		}
		st, lerr := db.LoadCacheMaintenance(context.Background())
		if lerr != nil {
			t.Fatal(lerr)
		}
		if st.Phase != "recovery" || st.NextDate != unit.from {
			t.Fatalf("cursor moved: %s %s, unit started at %s", st.Phase, st.NextDate, unit.from)
		}
	})
}

// The strict config reader keeps GetEnergyConfig's defaults and parsing.
func TestEnergyConfigStrictMatchesGetEnergyConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("needs a database")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	check := func(label string) {
		t.Helper()
		strict, err := db.energyConfigStrict(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := db.GetEnergyConfig(); got != strict {
			t.Fatalf("%s: strict %+v != %+v", label, strict, got)
		}
	}
	check("defaults")
	if err := db.SaveSettings(map[string]string{
		"energy.alpha": "0.123", "energy.beta": "oops", "energy.stress_drain_enabled": "true",
		"energy.alpha_factor_source": "manual", "energy.formula_version": "3", "energy.z_threshold": "",
	}); err != nil {
		t.Fatal(err)
	}
	check("overrides")
	if err := db.SaveSettings(map[string]string{"energy.alpha_factor_source": "bogus", "energy.formula_version": "x"}); err != nil {
		t.Fatal(err)
	}
	check("invalid values")
}

// (a) A confirmed rollback while capturing a historical Energy receipt (the
// non-strict journal) propagates inside a unit: the runner retries smaller and
// the receipt is written, instead of committing the Energy row without it.
func TestMaintenanceEnergyReceiptRollbackPropagates(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	countReceipts := func(db *DB) int {
		var n int
		if err := db.pool.QueryRow(context.Background(), `select count(*) from hdbt_decision_inputs where metric='energy_bank'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	var want int
	func() {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		runFullMaintenance(t, db)
		want = countReceipts(db)
	}()
	if want == 0 {
		t.Fatal("the reference run captured no Energy receipts")
	}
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
		match: func(sql string) bool { return strings.Contains(sql, "'energy_bank'::text as metric") }}
	db.pool = probe
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil })
	db.pool = orig
	if err != nil {
		t.Fatalf("the runner should retry the unit and finish: %v", err)
	}
	if hit != "derived" {
		t.Fatalf("fault fired in %q, want derived", hit)
	}
	if len(spans) < 2 || spans[1].from != spans[0].from {
		t.Fatalf("derived units %v: the failed unit must be retried from its own start", spans)
	}
	if got := countReceipts(db); got != want {
		t.Fatalf("Energy receipts: %d, want %d (none may be committed without its receipt)", got, want)
	}
}
