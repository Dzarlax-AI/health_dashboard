package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"health-receiver/internal/health"
)

// chronicRangeFixture seeds ~2.6 years of Recovery rolling_3d and Acute Risk
// rows with sparse gaps, ineligible days, a 20-day hole, a confirmed source
// epoch boundary, and 90 days of partially present prior chronic labels.
// Values come from a fixed LCG so the fixture (and the golden digest) is
// reproducible.
func seedChronicRangeFixture(t *testing.T, db *DB) (from, to string) {
	return seedChronicRangeFixtureUntil(t, db, time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC))
}

// seedChronicRangeFixtureUntil extends the same deterministic series (the LCG
// only appends) so earlier dates keep their values.
func seedChronicRangeFixtureUntil(t *testing.T, db *DB, end time.Time) (from, to string) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `UPDATE source_epochs SET end_date = '2024-06-30' WHERE epoch_id = $1`, InitialSourceEpoch); err != nil {
		t.Fatalf("close initial epoch: %v", err)
	}
	if err := db.UpsertSourceEpoch(SourceEpoch{
		EpochID: "source_2024_h2", StartDate: "2024-07-01", Kind: SourceEpochKindIngest,
		Description: "fixture epoch", DetectedBy: DetectedByManual, Confirmed: true,
	}); err != nil {
		t.Fatalf("seed epoch: %v", err)
	}
	state := uint64(42)
	next := func() float64 {
		state = state*6364136223846793005 + 1442695040888963407
		return float64(state>>11) / float64(1<<53)
	}
	start := time.Date(2023, 4, 1, 0, 0, 0, 0, time.UTC)
	holeFrom := time.Date(2024, 12, 1, 0, 0, 0, 0, time.UTC)
	holeTo := time.Date(2024, 12, 20, 0, 0, 0, 0, time.UTC)
	priorFrom := time.Date(2023, 4, 16, 0, 0, 0, 0, time.UTC)
	rangeFrom := time.Date(2023, 7, 15, 0, 0, 0, 0, time.UTC)

	var rDates, rReasons, rEpochs []string
	var rValues []*float64
	var rEligible []bool
	var aDates, aEpochs []string
	var aValues []float64
	var pDates, pKinds []string
	var pValues []float64
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		ds := d.Format(isoDate)
		epoch := InitialSourceEpoch
		if ds >= "2024-07-01" {
			epoch = "source_2024_h2"
		}
		u := next()
		inHole := !d.Before(holeFrom) && !d.After(holeTo)
		switch {
		case inHole || u < 0.05:
			// no row
		case u < 0.10:
			rDates, rValues, rEligible = append(rDates, ds), append(rValues, nil), append(rEligible, false)
			rReasons, rEpochs = append(rReasons, health.SleepEligibilitySleepTotalOutOfRange), append(rEpochs, epoch)
		default:
			v := 0.90 + (next()-0.5)*0.08
			if d.After(time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)) && d.Before(time.Date(2025, 3, 15, 0, 0, 0, 0, time.UTC)) {
				v -= 0.12 // sustained deterioration
			}
			rDates, rValues, rEligible = append(rDates, ds), append(rValues, &v), append(rEligible, true)
			rReasons, rEpochs = append(rReasons, health.SleepEligibilityOK), append(rEpochs, epoch)
		}
		if next() < 0.8 {
			ev := 0.0
			if next() < 0.3 {
				ev = 1
			}
			aDates, aValues, aEpochs = append(aDates, ds), append(aValues, ev), append(aEpochs, epoch)
		}
		if !d.Before(priorFrom) && d.Before(rangeFrom) && next() < 0.7 {
			pDates, pKinds = append(pDates, ds, ds), append(pKinds, TargetKindChronicLabel, TargetKindChronicAcuteDensity)
			a, b := 0.0, 0.0
			if next() < 0.3 {
				a = 1
			}
			if next() < 0.3 {
				b = 1
			}
			pValues = append(pValues, a, b)
		}
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO target_snapshots (date, sub_score, target_kind, target_value, eligible, eligibility_reason, source_epoch, formula_version, computed_at)
		SELECT u.d, $1, $2, u.v, u.e, u.r, u.ep, 1, NOW()
		  FROM unnest($3::text[], $4::float8[], $5::bool[], $6::text[], $7::text[]) AS u(d, v, e, r, ep)`,
		SubScoreRecoveryStability, TargetKindRolling3d, rDates, rValues, rEligible, rReasons, rEpochs); err != nil {
		t.Fatalf("seed recovery: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO target_snapshots (date, sub_score, target_kind, target_value, eligible, eligibility_reason, source_epoch, formula_version, computed_at)
		SELECT u.d, $1, $2, u.v, TRUE, 'ok', u.ep, 1, NOW()
		  FROM unnest($3::text[], $4::float8[], $5::text[]) AS u(d, v, ep)`,
		SubScoreAcuteRisk, TargetKindEventT1T3, aDates, aValues, aEpochs); err != nil {
		t.Fatalf("seed acute: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO target_snapshots (date, sub_score, target_kind, target_value, eligible, eligibility_reason, source_epoch, formula_version, computed_at)
		SELECT u.d, $1, u.k, u.v, TRUE, 'ok', $2, 2, NOW()
		  FROM unnest($3::text[], $4::text[], $5::float8[]) AS u(d, k, v)`,
		SubScoreChronicLoad, InitialSourceEpoch, pDates, pKinds, pValues); err != nil {
		t.Fatalf("seed prior chronic labels: %v", err)
	}
	return rangeFrom.Format(isoDate), time.Date(2025, 12, 5, 0, 0, 0, 0, time.UTC).Format(isoDate)
}

func clearChronicOutputs(t *testing.T, db *DB, from string) {
	t.Helper()
	ctx := context.Background()
	for _, q := range []string{
		`DELETE FROM target_snapshots WHERE sub_score = 'chronic_load' AND date >= $1`,
		`DELETE FROM feature_snapshots WHERE sub_score = 'chronic_load' AND date >= $1`,
		`DELETE FROM naive_baselines WHERE sub_score = 'chronic_load' AND date >= $1`,
	} {
		if _, err := db.pool.Exec(ctx, q, from); err != nil {
			t.Fatalf("clear outputs: %v", err)
		}
	}
}

type chronicRunResult struct {
	written   int
	errText   string
	digest    string
	receipts  string
	counts    map[string]int
	elapsed   time.Duration
	stmts     int
	fallbacks int64
}

// stmtPool counts statements issued directly or inside transactions begun
// through it (savepoints included). BEGIN/COMMIT themselves are not counted.
type stmtPool struct {
	storagePool
	n *int
}

func (p stmtPool) Exec(ctx context.Context, sql string, a ...any) (pgconn.CommandTag, error) {
	*p.n++
	return p.storagePool.Exec(ctx, sql, a...)
}
func (p stmtPool) Query(ctx context.Context, sql string, a ...any) (pgx.Rows, error) {
	*p.n++
	return p.storagePool.Query(ctx, sql, a...)
}
func (p stmtPool) QueryRow(ctx context.Context, sql string, a ...any) pgx.Row {
	*p.n++
	return p.storagePool.QueryRow(ctx, sql, a...)
}
func (p stmtPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.storagePool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return stmtTx{Tx: tx, n: p.n, wrote: new(bool)}, nil
}

type stmtTx struct {
	pgx.Tx
	n      *int
	wrote  *bool // set once a chronic chunk write ran inside this transaction
	nested bool  // a savepoint: faults target top-level transactions only
}

// Test seams for transaction-level faults. Counters are consumed one-shot.
var (
	testFailTxProbes int // next N capture-flag probes inside a transaction fail
	testLoseCommitAt int // the Nth Commit (1-based) commits, then reports a connection error
	testCommits      int
	testCommitPgErr  bool // the Nth write Commit is rejected by the server (rolled back) instead
	testFailRollback bool // Rollback of a write transaction reports a failure
)

type probeErrRow struct{ err error }

func (r probeErrRow) Scan(...any) error { return r.err }

func (x stmtTx) Commit(ctx context.Context) error {
	if x.nested || !*x.wrote {
		return x.Tx.Commit(ctx)
	}
	testCommits++
	if testCommitPgErr && testLoseCommitAt > 0 && testCommits == testLoseCommitAt {
		_ = x.Tx.Rollback(ctx)
		return &pgconn.PgError{Code: "40001", Message: "could not serialize access"}
	}
	err := x.Tx.Commit(ctx)
	if err == nil && testLoseCommitAt > 0 && testCommits == testLoseCommitAt {
		return fmt.Errorf("connection reset after commit")
	}
	return err
}

func (x stmtTx) Rollback(ctx context.Context) error {
	err := x.Tx.Rollback(ctx)
	if !x.nested && *x.wrote && testFailRollback {
		return fmt.Errorf("injected rollback failure")
	}
	return err
}

func (x stmtTx) Exec(ctx context.Context, sql string, a ...any) (pgconn.CommandTag, error) {
	*x.n++
	if strings.Contains(sql, "INTO naive_baselines") || strings.Contains(sql, "INTO target_snapshots") {
		*x.wrote = true
	}
	return x.Tx.Exec(ctx, sql, a...)
}
func (x stmtTx) Query(ctx context.Context, sql string, a ...any) (pgx.Rows, error) {
	*x.n++
	return x.Tx.Query(ctx, sql, a...)
}
func (x stmtTx) QueryRow(ctx context.Context, sql string, a ...any) pgx.Row {
	if sql == decisionCaptureProbeSQL && testFailTxProbes > 0 {
		testFailTxProbes--
		return probeErrRow{fmt.Errorf("injected probe failure")}
	}
	*x.n++
	return x.Tx.QueryRow(ctx, sql, a...)
}
func (x stmtTx) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := x.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return stmtTx{Tx: tx, n: x.n, wrote: x.wrote, nested: true}, nil
}

// chronicReceipts digests the chronic decision receipts (everything except
// captured_at) and counts them per metric.
func chronicReceipts(t *testing.T, db *DB) (string, map[string]int) {
	t.Helper()
	ctx := context.Background()
	var digest string
	if err := db.pool.QueryRow(ctx, `select coalesce(md5(string_agg(concat_ws('|',metric,decision_key,input_hash,formula_version,inputs::text,result::text),E'\n' order by metric,decision_key,input_hash)),'')
		from hdbt_decision_inputs where metric in ('chip_targets','chip_baseline','chip_features') and decision_key like '%chronic_load%'`).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	rows, err := db.pool.Query(ctx, `select metric,count(*) from hdbt_decision_inputs where decision_key like '%chronic_load%' group by 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var m string
		var n int
		if err := rows.Scan(&m, &n); err != nil {
			t.Fatal(err)
		}
		counts[m] = n
	}
	return digest, counts
}

// runChronicRange clears the range outputs and receipts, then runs the writer
// on the shared pool (tx=false) or inside one maintenance transaction (tx=true).
func runChronicRange(t *testing.T, db *DB, from, to string, batch, brokenEpochPreload bool) chronicRunResult {
	return runChronicRangeIn(t, db, from, to, batch, brokenEpochPreload, false)
}

func runChronicRangeIn(t *testing.T, db *DB, from, to string, batch, brokenEpochPreload, tx bool) chronicRunResult {
	t.Helper()
	ctx := context.Background()
	clearChronicOutputs(t, db, from)
	if _, err := db.pool.Exec(ctx, `delete from hdbt_decision_inputs`); err != nil {
		t.Fatal(err)
	}
	chronicLoadBatchWrites = batch
	defer func() { chronicLoadBatchWrites = true }()
	orig := db.pool
	defer func() { db.pool = orig }()
	res := chronicRunResult{}
	db.pool = stmtPool{storagePool: orig, n: &res.stmts}
	fallbacksBefore := chronicRangeFallbacks.Load()

	run := func(d *DB) (int, error) {
		if brokenEpochPreload {
			// Same sentinel the loader returns when the catalogue read fails.
			return d.backfillChronicLoadSnapshots(from, to, &sourceEpochRunCache{db: d})
		}
		return d.BackfillChronicLoadSnapshots(from, to)
	}
	started := time.Now()
	var n int
	var err error
	if tx {
		var txn pgx.Tx
		txn, err = db.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n, err = run(&DB{pool: &cacheTransaction{Tx: txn, ctx: ctx}})
		if cerr := txn.Commit(ctx); cerr != nil {
			if err == nil {
				err = cerr
			}
		}
	} else {
		n, err = run(db)
	}
	res.written, res.elapsed = n, time.Since(started)
	res.fallbacks = chronicRangeFallbacks.Load() - fallbacksBefore
	if err != nil {
		res.errText = err.Error()
	}
	db.pool = orig
	res.digest = readinessIOOutputDigest(t, db)
	res.receipts, res.counts = chronicReceipts(t, db)
	return res
}

// Golden digest of the full output set, produced by the per-date writer on
// origin/main (43c266e) before the range writer existed, from the fixture above.
const chronicRangeGoldenDigest = "f2a5cbf0f560e7630fd62469322cd754"

func TestChronicLoadRangeWriterMatchesPerDate(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	from, to := seedChronicRangeFixture(t, db)

	for _, brokenEpochs := range []bool{false, true} {
		old := runChronicRange(t, db, from, to, false, brokenEpochs)
		neu := runChronicRange(t, db, from, to, true, brokenEpochs)
		t.Logf("broken_epoch_preload=%v range=%s..%s per_date: written=%d elapsed=%s stmts=%d | batched: written=%d elapsed=%s stmts=%d",
			brokenEpochs, from, to, old.written, old.elapsed, old.stmts, neu.written, neu.elapsed, neu.stmts)
		if neu.fallbacks != 0 {
			t.Fatalf("batched run fell back %d times", neu.fallbacks)
		}
		if old.errText != "" || neu.errText != "" {
			t.Fatalf("unexpected errors: old=%q new=%q", old.errText, neu.errText)
		}
		if old.written != neu.written || old.digest != neu.digest {
			t.Fatalf("batched output differs: written %d vs %d, digest %s vs %s", old.written, neu.written, old.digest, neu.digest)
		}
		if !brokenEpochs && neu.digest != chronicRangeGoldenDigest {
			t.Fatalf("digest %s != golden from original code %s", neu.digest, chronicRangeGoldenDigest)
		}
	}
}

// countArchitectureStatements measures the shared sleep-architecture loader on
// its own. It deliberately reads in 90-day batches (a separate bounded-memory
// design), so its statements are subtracted to isolate the chronic writer.
func countArchitectureStatements(t *testing.T, db *DB, from, to string) int {
	t.Helper()
	n := 0
	orig := db.pool
	db.pool = stmtPool{storagePool: orig, n: &n}
	defer func() { db.pool = orig }()
	if _, err := db.LoadSleepArchitectureFeatures(from, to); err != nil {
		t.Fatalf("load architecture: %v", err)
	}
	return n
}

func chronicOwnStatements(t *testing.T, db *DB, from string, dates int) (int, chronicRunResult) {
	t.Helper()
	fromT, _ := time.Parse(isoDate, from)
	to := fromT.AddDate(0, 0, dates-1).Format(isoDate)
	res := runChronicRange(t, db, from, to, true, false)
	if res.errText != "" || res.written != dates || res.fallbacks != 0 {
		t.Fatalf("%d dates: written=%d err=%q fallbacks=%d", dates, res.written, res.errText, res.fallbacks)
	}
	return res.stmts - countArchitectureStatements(t, db, from, to), res
}

// A chunk costs a fixed number of statements; the sleep-architecture loader is
// excluded. 1024 dates is one chunk, 1025 dates is two.
func TestChronicLoadRangeWriterStatementCountIsBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	from, _ := seedChronicRangeFixtureUntil(t, db, time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC))

	n30, _ := chronicOwnStatements(t, db, from, 30)
	n875, _ := chronicOwnStatements(t, db, from, 875)
	n1024, _ := chronicOwnStatements(t, db, from, 1024)
	n1025, _ := chronicOwnStatements(t, db, from, 1025)
	t.Logf("application SQL statements (tx control excluded, shared architecture loader excluded): 30=%d 875=%d 1024=%d 1025=%d", n30, n875, n1024, n1025)
	if n30 != n875 || n875 != n1024 {
		t.Fatalf("statement count grows within one chunk: %d %d %d", n30, n875, n1024)
	}
	// Application SQL statements (transaction control not counted), capture off.
	if n1024 != 14 || n1025 != 22 {
		t.Fatalf("application SQL statements: 1024 dates=%d (want 14), 1025 dates=%d (want 22)", n1024, n1025)
	}
}

// Real chunk boundary: the baseline on day 1025 depends on the label of day
// 1024 (prior-label carry-over), so a wrong carry-over changes the digest.
func TestChronicLoadRangeWriterCrossesChunkBoundary(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	from, _ := seedChronicRangeFixtureUntil(t, db, time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC))
	fromT, _ := time.Parse(isoDate, from)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO settings(key,value) VALUES ($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, SettingDecisionCapture); err != nil {
		t.Fatal(err)
	}
	for _, dates := range []int{1024, 1025} {
		to := fromT.AddDate(0, 0, dates-1).Format(isoDate)
		old := runChronicRange(t, db, from, to, false, false)
		neu := runChronicRange(t, db, from, to, true, false)
		if old.errText != "" || neu.errText != "" || neu.fallbacks != 0 {
			t.Fatalf("%d dates: errors old=%q new=%q fallbacks=%d", dates, old.errText, neu.errText, neu.fallbacks)
		}
		if old.written != dates || neu.written != dates || old.digest != neu.digest || old.receipts != neu.receipts {
			t.Fatalf("%d dates differ: written %d/%d output %s/%s receipts %s/%s", dates, old.written, neu.written, old.digest, neu.digest, old.receipts, neu.receipts)
		}
	}
}

func installChronicFault(t *testing.T, db *DB, ddl string, cleanup string) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, ddl); err != nil {
		t.Fatalf("install fault: %v", err)
	}
	t.Cleanup(func() { _, _ = db.pool.Exec(context.Background(), cleanup) })
}

func chronicFaultOnTargetInsert(date string) string {
	return fmt.Sprintf(`
	create table t4_writes(date text, kind text);
	create function t4_fault() returns trigger language plpgsql as $$ begin
	  if new.sub_score='chronic_load' then insert into t4_writes values (new.date,new.target_kind); end if;
	  if new.sub_score='chronic_load' and new.target_kind='chronic_label' and new.date='%s' then raise exception 'injected target failure'; end if;
	  return new; end $$;
	create trigger t4_fault before insert or update on target_snapshots for each row execute function t4_fault()`, date)
}

const chronicFaultTargetCleanup = `drop trigger if exists t4_fault on target_snapshots; drop function if exists t4_fault(); drop table if exists t4_writes`

func enableCapture(t *testing.T, db *DB) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO settings(key,value) VALUES ($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, SettingDecisionCapture); err != nil {
		t.Fatal(err)
	}
}

func requireSameChronicRun(t *testing.T, label string, old, neu chronicRunResult) {
	t.Helper()
	if old.written != neu.written || old.errText != neu.errText || old.digest != neu.digest || old.receipts != neu.receipts {
		t.Fatalf("%s differs: written %d/%d err %q/%q output %s/%s receipts %s/%s counts %v/%v",
			label, old.written, neu.written, old.errText, neu.errText, old.digest, neu.digest, old.receipts, neu.receipts, old.counts, neu.counts)
	}
}

// A failed target insert in the middle of a chunk must leave exactly what the
// per-date writer leaves: same rows, same decision receipts (no baseline
// receipts for a label the per-date writer never admitted), same error.
func TestChronicLoadRangeWriterTargetFailureParity(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	from, _ := seedChronicRangeFixture(t, db)
	enableCapture(t, db)
	to := "2025-01-14"
	installChronicFault(t, db, chronicFaultOnTargetInsert("2025-01-12"), chronicFaultTargetCleanup)
	from = "2025-01-10"
	old := runChronicRange(t, db, from, to, false, false)
	neu := runChronicRange(t, db, from, to, true, false)
	if old.errText == "" || old.written != 4 {
		t.Fatalf("fault did not take effect: written=%d err=%q", old.written, old.errText)
	}
	if neu.fallbacks != 1 {
		t.Fatalf("expected one fallback, got %d", neu.fallbacks)
	}
	requireSameChronicRun(t, "target failure", old, neu)
}

// Capture failing for one date must not silently drop every receipt of the
// batch: the chunk falls back and the per-date writer keeps best-effort capture
// at its own granularity. Also run inside one maintenance transaction: the
// rolled-back chunk must leave the caller's transaction usable.
func TestChronicLoadRangeWriterCaptureFailureParity(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	seedChronicRangeFixture(t, db)
	enableCapture(t, db)
	installChronicFault(t, db, `
		create function t4_capture_fault() returns trigger language plpgsql as $$ begin
		  if new.metric='chip_features' and new.decision_key like '2025-01-12/%' then raise exception 'injected capture failure'; end if;
		  return new; end $$;
		create trigger t4_capture_fault before insert on hdbt_decision_inputs for each row execute function t4_capture_fault()`,
		`drop trigger if exists t4_capture_fault on hdbt_decision_inputs; drop function if exists t4_capture_fault()`)
	from, to := "2025-01-10", "2025-01-14"
	for _, tx := range []bool{false, true} {
		old := runChronicRangeIn(t, db, from, to, false, false, tx)
		neu := runChronicRangeIn(t, db, from, to, true, false, tx)
		if old.errText != "" || old.written != 5 || old.counts["chip_features"] != 4 {
			t.Fatalf("tx=%v fault did not take effect: written=%d err=%q counts=%v", tx, old.written, old.errText, old.counts)
		}
		if neu.fallbacks != 1 {
			t.Fatalf("tx=%v expected one fallback, got %d", tx, neu.fallbacks)
		}
		requireSameChronicRun(t, fmt.Sprintf("capture failure tx=%v", tx), old, neu)
	}
}

// A failure in a later chunk keeps the committed prefix and replays only the
// failed chunk and the suffix, starting from the prefix's prior-label state.
func TestChronicLoadRangeWriterLaterChunkFailureKeepsPrefix(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	seedChronicRangeFixture(t, db)
	enableCapture(t, db)
	chronicRangeChunkDates = 3
	defer func() { chronicRangeChunkDates = 1024 }()
	installChronicFault(t, db, chronicFaultOnTargetInsert("2025-01-14"), chronicFaultTargetCleanup)
	from, to := "2025-01-10", "2025-01-18" // chunks 10-12, 13-15 (fails on 14), 16-18

	old := runChronicRange(t, db, from, to, false, false)
	neu := runChronicRange(t, db, from, to, true, false)
	if old.errText == "" {
		t.Fatal("fault did not take effect")
	}
	if neu.fallbacks != 1 {
		t.Fatalf("expected one fallback, got %d", neu.fallbacks)
	}
	requireSameChronicRun(t, "later chunk failure", old, neu)

	// The log table holds the batched run's writes (the per-date run's came
	// first and were cleared with the outputs? no: count only the last run).
	var prefixWrites int
	if err := db.pool.QueryRow(context.Background(),
		`select count(*) from t4_writes where date between '2025-01-10' and '2025-01-12'`).Scan(&prefixWrites); err != nil {
		t.Fatal(err)
	}
	// Per-date run wrote each prefix row once (6 rows), the batched run once
	// more (6): a replay of the committed prefix would make it 18.
	if prefixWrites != 12 {
		t.Fatalf("committed prefix was rewritten: %d prefix writes, want 12", prefixWrites)
	}
}

// With decision capture on, the batched statements must publish the same
// receipts (keys, input hashes, inputs, results) as the per-date statements,
// and the run must complete on the batched path without falling back.
func TestChronicLoadRangeWriterDecisionJournalParity(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	seedChronicRangeFixture(t, db)
	enableCapture(t, db)
	const from, to = "2025-01-10", "2025-05-10"
	const dates = 121
	old := runChronicRange(t, db, from, to, false, false)
	neu := runChronicRange(t, db, from, to, true, false)
	if neu.fallbacks != 0 || old.errText != "" || neu.errText != "" {
		t.Fatalf("batched run must complete directly: fallbacks=%d old=%q new=%q", neu.fallbacks, old.errText, neu.errText)
	}
	want := map[string]int{"chip_targets": 2 * dates, "chip_baseline": 2 * dates, "chip_features": dates}
	for metric, n := range want {
		if neu.counts[metric] != n || old.counts[metric] != n {
			t.Fatalf("%s receipts: per-date %d batched %d want %d", metric, old.counts[metric], neu.counts[metric], n)
		}
	}
	requireSameChronicRun(t, "journal parity", old, neu)
}

// A commit whose outcome is unknown (connection lost after the server
// committed) must not be replayed: the run stops with an explicit error and
// the confirmed-prefix count.
func TestChronicLoadRangeWriterUnknownCommitOutcomeIsNotReplayed(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	seedChronicRangeFixture(t, db)
	chronicRangeChunkDates = 3
	defer func() { chronicRangeChunkDates = 1024 }()
	const from, to = "2025-01-10", "2025-01-18" // chunks of 3; the second commit is lost
	testCommits, testLoseCommitAt = 0, 2
	defer func() { testCommits, testLoseCommitAt = 0, 0 }()

	res := runChronicRange(t, db, from, to, true, false)
	if res.errText == "" || !strings.Contains(res.errText, "commit outcome unknown") {
		t.Fatalf("want explicit unknown-outcome error, got %q", res.errText)
	}
	if res.written != 3 || res.fallbacks != 0 {
		t.Fatalf("written=%d fallbacks=%d, want the confirmed prefix of 3 and no replay", res.written, res.fallbacks)
	}
	var rows int
	if err := db.pool.QueryRow(context.Background(), `select count(*) from target_snapshots where sub_score='chronic_load' and date between $1 and '2025-01-15'`, from).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 12 { // two chunks committed on the server (6 dates x 2 kinds); the third never ran
		t.Fatalf("server holds %d target rows for the committed chunks, want 12", rows)
	}
	var later int
	if err := db.pool.QueryRow(context.Background(), `select count(*) from target_snapshots where sub_score='chronic_load' and date > '2025-01-15'`).Scan(&later); err != nil {
		t.Fatal(err)
	}
	if later != 0 {
		t.Fatalf("suffix was written after an unknown outcome: %d rows", later)
	}
}

// If the capture-flag probe fails once while capture is enabled, the batched
// statement must not silently run unjournaled: the chunk falls back and the
// receipts end up identical to the per-date run.
func TestChronicLoadRangeWriterProbeFailureKeepsReceipts(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	seedChronicRangeFixture(t, db)
	enableCapture(t, db)
	const from, to = "2025-01-10", "2025-01-14"
	old := runChronicRange(t, db, from, to, false, false)
	testFailTxProbes = 1
	defer func() { testFailTxProbes = 0 }()
	neu := runChronicRange(t, db, from, to, true, false)
	if testFailTxProbes != 0 {
		t.Fatal("probe fault was not consumed")
	}
	if neu.fallbacks != 1 {
		t.Fatalf("expected one fallback, got %d", neu.fallbacks)
	}
	if neu.counts["chip_targets"] != 10 || neu.counts["chip_baseline"] != 10 || neu.counts["chip_features"] != 5 {
		t.Fatalf("receipts were dropped: %v", neu.counts)
	}
	requireSameChronicRun(t, "probe failure", old, neu)
}

// A server-rejected top-level COMMIT (e.g. 40001) means nothing committed: the
// chunk and suffix are replayed per-date, matching the per-date result.
func TestChronicLoadRangeWriterRejectedCommitIsReplayed(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	seedChronicRangeFixture(t, db)
	enableCapture(t, db)
	chronicRangeChunkDates = 3
	defer func() { chronicRangeChunkDates = 1024 }()
	const from, to = "2025-01-10", "2025-01-18"
	old := runChronicRange(t, db, from, to, false, false)
	testCommits, testLoseCommitAt, testCommitPgErr = 0, 2, true
	defer func() { testCommits, testLoseCommitAt, testCommitPgErr = 0, 0, false }()
	neu := runChronicRange(t, db, from, to, true, false)
	if neu.fallbacks != 1 || neu.errText != "" {
		t.Fatalf("fallbacks=%d err=%q, want one replay and no error", neu.fallbacks, neu.errText)
	}
	requireSameChronicRun(t, "rejected commit", old, neu)
}

// If rolling back a failed chunk itself fails, the outcome is unknown: no replay.
func TestChronicLoadRangeWriterRollbackFailureIsNotReplayed(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-year fixture")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	seedChronicRangeFixture(t, db)
	installChronicFault(t, db, chronicFaultOnTargetInsert("2025-01-12"), chronicFaultTargetCleanup)
	testFailRollback = true
	defer func() { testFailRollback = false }()
	res := runChronicRange(t, db, "2025-01-10", "2025-01-14", true, false)
	if res.fallbacks != 0 || !strings.Contains(res.errText, "rollback failed") || !strings.Contains(res.errText, "outcome unknown") {
		t.Fatalf("fallbacks=%d err=%q, want fatal rollback error and no replay", res.fallbacks, res.errText)
	}
	if res.written != 0 {
		t.Fatalf("written=%d, want 0", res.written)
	}
}
