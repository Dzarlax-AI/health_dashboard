package storage

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// seedPhaseChunkFixture writes ~a year of inputs that exercise every phase the
// maintenance runner chunks: heart_rate/sleep stages from the baseline fixture,
// plus HRV, resting HR, sleep totals, steps, calories and exercise through
// metric_points so the aggregate phase builds daily_scores from them. It
// contains a short and a long calendar gap (no HRV/RHR/sleep at all, which
// takes the readiness "no data" path), days with only one of the metrics,
// suspect points, a confirmed source epoch boundary, and both Belgrade DST
// changes (2024-03-31, 2024-10-27).
func seedPhaseChunkFixture(t *testing.T, db *DB, from, to string) *time.Location {
	t.Helper()
	ctx := context.Background()
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	seedBaselineParityFixture(t, db, loc, from, to, 6, 60)
	if _, err := db.pool.Exec(ctx, `UPDATE source_epochs SET end_date = '2024-06-30' WHERE epoch_id = $1`, InitialSourceEpoch); err != nil {
		t.Fatalf("close initial epoch: %v", err)
	}
	if err := db.UpsertSourceEpoch(SourceEpoch{
		EpochID: "source_2024_h2", StartDate: "2024-07-01", Kind: SourceEpochKindIngest,
		Description: "fixture epoch", DetectedBy: DetectedByManual, Confirmed: true,
	}); err != nil {
		t.Fatalf("seed epoch: %v", err)
	}
	receipt := insertTestRawRecord(t, db, "phase-chunk-fixture")
	fromT, _ := time.ParseInLocation(isoDate, from, loc)
	toT, _ := time.ParseInLocation(isoDate, to, loc)

	var names, units, dates, sources, qualities []string
	var qtys []float64
	add := func(metric, unit string, at time.Time, qty float64, source, quality string) {
		names, units = append(names, metric), append(units, unit)
		dates, qtys = append(dates, at.In(loc).Format(baselineFixtureLayout)), append(qtys, qty)
		sources, qualities = append(sources, source), append(qualities, quality)
	}
	state := uint64(7)
	rnd := func() float64 {
		state = state*6364136223846793005 + 1442695040888963407
		return float64(state>>11) / float64(1<<53)
	}
	i := 0
	for d := fromT; !d.After(toT); d = d.AddDate(0, 0, 1) {
		ds := d.Format(isoDate)
		i++
		shortGap := ds >= "2024-02-10" && ds <= "2024-02-16"
		longGap := ds >= "2024-08-05" && ds <= "2024-09-10"
		at := func(h, m int) time.Time { return time.Date(d.Year(), d.Month(), d.Day(), h, m, 0, 0, loc) }
		if !shortGap && !longGap {
			if i%9 != 4 {
				q := "ok"
				if i%41 == 0 {
					q = "suspect"
				}
				add("heart_rate_variability", "ms", at(6, 40), 45+rnd()*30-float64(i%60)/6, "Apple Watch", q)
			}
			if i%11 != 6 {
				add("resting_heart_rate", "bpm", at(7, 5), 52+rnd()*8, "Apple Watch", "ok")
			}
			if i%13 != 2 {
				total := 6.2 + rnd()*2.3
				add("sleep_total", "hr", at(7, 10), total, "Apple Watch", "ok")
				add("sleep_deep", "hr", at(7, 10), total*0.16, "Apple Watch", "ok")
				add("sleep_rem", "hr", at(7, 10), total*0.22, "Apple Watch", "ok")
				add("sleep_core", "hr", at(7, 10), total*0.55, "Apple Watch", "ok")
				add("sleep_awake", "hr", at(7, 10), total*0.07, "Apple Watch", "ok")
				if i%7 == 0 { // competing coarse source
					add("sleep_total", "hr", at(7, 12), total-1.5, "RingConn", "ok")
					add("sleep_unspecified", "hr", at(7, 12), total-1.5, "RingConn", "ok")
				}
			}
		}
		if i%10 != 3 {
			add("step_count", "count", at(12, 0), 3000+rnd()*7000, "Apple Watch", "ok")
			add("active_energy", "kcal", at(12, 0), 250+rnd()*500, "Apple Watch", "ok")
			add("apple_exercise_time", "min", at(12, 0), rnd()*70, "Apple Watch", "ok")
		}
		if len(names) >= 50000 {
			flushPhaseFixture(t, db, receipt, &names, &units, &dates, &qtys, &sources, &qualities)
		}
	}
	flushPhaseFixture(t, db, receipt, &names, &units, &dates, &qtys, &sources, &qualities)
	// Formula 5 scores night vitals only: Apple Watch nights follow the baseline fixture's own onset and wake
	// (so its stage points cover the episode), the same gaps and the same source epochs.
	seedNightVitals(t, db, from, to,
		`(day not between '2024-02-10' and '2024-02-16') and (day not between '2024-08-05' and '2024-09-10') and (i % 17) <> 0 and (i % 13) <> 0`,
		`(case when day <= '2024-06-30' then '`+InitialSourceEpoch+`' else 'source_2024_h2' end)`,
		`(((day-1)::text||' 23:00:00')::timestamp + (i % 3) * interval '30 minutes') at time zone 'Europe/Belgrade'`,
		`((day::text||' 05:30:00')::timestamp + (i % 6) * interval '30 minutes') at time zone 'Europe/Belgrade'`)
	db.EnsureEnergySnapshotsTable()
	return loc
}

func flushPhaseFixture(t testing.TB, db *DB, receipt int64, names, units, dates *[]string, qtys *[]float64, sources, qualities *[]string) {
	t.Helper()
	if len(*names) == 0 {
		return
	}
	if _, err := db.pool.Exec(context.Background(), `
		INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality)
		SELECT $1, u.n, u.un, u.d, u.q, u.s, u.ql
		  FROM unnest($2::text[], $3::text[], $4::text[], $5::float8[], $6::text[], $7::text[]) AS u(n, un, d, q, s, ql)
		ON CONFLICT DO NOTHING`, receipt, *names, *units, *dates, *qtys, *sources, *qualities); err != nil {
		t.Fatalf("seed points: %v", err)
	}
	*names, *units, *dates, *qtys, *sources, *qualities = nil, nil, nil, nil, nil, nil
}

// phaseOutputTables lists every table the chunked phases write, with the only
// wall-clock columns removed: computed_at (daily_scores, target_snapshots,
// feature_snapshots, naive_baselines, energy_snapshots) and captured_at
// (hdbt_decision_inputs). Everything else is compared as the row's text.
var phaseOutputTables = []struct{ name, query string }{
	{"daily_scores", `select (to_jsonb(r) - 'computed_at')::text from daily_scores r order by date`},
	{"target_snapshots", `select (to_jsonb(r) - 'computed_at')::text from target_snapshots r order by date, sub_score, target_kind`},
	{"feature_snapshots", `select (to_jsonb(r) - 'computed_at')::text from feature_snapshots r order by date, sub_score`},
	{"naive_baselines", `select (to_jsonb(r) - 'computed_at')::text from naive_baselines r order by date, sub_score, target_kind, baseline_kind`},
	{"energy_snapshots", `select (to_jsonb(r) - 'computed_at')::text from energy_snapshots r order by ts_bucket`},
	{"hdbt_decision_inputs", `select (to_jsonb(r) - 'captured_at')::text from hdbt_decision_inputs r order by metric, decision_key, input_hash`},
}

func phaseOutputs(t testing.TB, db *DB) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, tbl := range phaseOutputTables {
		rows, err := db.pool.Query(context.Background(), tbl.query)
		if err != nil {
			t.Fatalf("%s: %v", tbl.name, err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out[tbl.name] = append(out[tbl.name], s)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func comparePhaseOutputs(t *testing.T, label string, want, got map[string][]string) {
	t.Helper()
	for _, tbl := range phaseOutputTables {
		w, g := want[tbl.name], got[tbl.name]
		if len(w) != len(g) {
			t.Errorf("%s: %s has %d rows, want %d", label, tbl.name, len(g), len(w))
			continue
		}
		for i := range w {
			if w[i] != g[i] {
				k := 0
				for k < len(w[i]) && k < len(g[i]) && w[i][k] == g[i][k] {
					k++
				}
				lo := max(0, k-200)
				t.Errorf("%s: %s row %d differs at byte %d\n got: ...%s\nwant: ...%s", label, tbl.name, i, k, g[i][lo:min(len(g[i]), k+200)], w[i][lo:min(len(w[i]), k+200)])
				break
			}
		}
	}
}

type phaseConfig struct {
	chunk          int
	derivedRange   bool
	chronicBatched bool
	sustained      int // sustained unit span; 0 follows chunk
	// perDateWriters runs baseline and sustained through their original per-date
	// writers, one date per unit, so the reference shares no range-writer code.
	perDateWriters bool
}

func (c phaseConfig) apply() func() {
	oc, od, ob, os := maintenancePhaseChunkDates, maintenanceDerivedRange, chronicLoadBatchWrites, maintenanceSustainedChunkDates
	opd, obl := maintenancePerDateWriters, baselineMaintenanceChunkDates
	maintenancePerDateWriters = c.perDateWriters
	if c.perDateWriters {
		baselineMaintenanceChunkDates = 1
	}
	maintenancePhaseChunkDates, maintenanceDerivedRange, chronicLoadBatchWrites = c.chunk, c.derivedRange, c.chronicBatched
	maintenanceSustainedChunkDates = c.chunk
	if c.sustained > 0 {
		maintenanceSustainedChunkDates = c.sustained
	}
	return func() {
		maintenancePhaseChunkDates, maintenanceDerivedRange, chronicLoadBatchWrites = oc, od, ob
		maintenanceSustainedChunkDates = os
		maintenancePerDateWriters, baselineMaintenanceChunkDates = opd, obl
	}
}

// legacyPhases is the pre-chunking behaviour: one date per unit, per-date
// readiness, per-date chronic writer.
var legacyPhases = phaseConfig{chunk: 1, derivedRange: false, chronicBatched: false, perDateWriters: true}

func runFullMaintenance(t *testing.T, db *DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	if err := db.RunCacheMaintenance(ctx, "Europe/Belgrade", func([]string) error { return nil }); err != nil {
		t.Fatalf("RunCacheMaintenance: %v", err)
	}
}

// TestMaintenancePhaseChunksMatchPerDate runs the whole identity runner on a
// 2024 fixture (both DST changes, gaps, an epoch boundary) once the legacy
// per-date way and then with chunks of 1, 7 and 32 dates, and compares every
// table the phases write row for row.
func TestMaintenancePhaseChunksMatchPerDate(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-12-31"
	arm := func(cfg phaseConfig) map[string][]string {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		defer cfg.apply()()
		runFullMaintenance(t, db)
		return phaseOutputs(t, db)
	}
	want := arm(legacyPhases)
	for _, tbl := range []string{"daily_scores", "target_snapshots", "feature_snapshots", "naive_baselines", "energy_snapshots", "hdbt_decision_inputs"} {
		if len(want[tbl]) < 300 {
			t.Fatalf("fixture too weak: %s has %d rows", tbl, len(want[tbl]))
		}
	}
	readiness := 0
	for _, r := range want["daily_scores"] {
		if strings.Contains(r, `"readiness": `) && !strings.Contains(r, `"readiness": null`) {
			readiness++
		}
	}
	// Formula 5 scores only nights with vitals and a calendar baseline; the baseline fixture's own stage
	// points mark many of the seeded nights partial, so far fewer dates score than under formula 4.
	if readiness < 100 {
		t.Fatalf("fixture too weak: %d readiness rows", readiness)
	}
	for _, chunk := range []int{1, 7, 32} {
		t.Run(fmt.Sprintf("chunk=%d", chunk), func(t *testing.T) {
			got := arm(phaseConfig{chunk: chunk, derivedRange: true, chronicBatched: true})
			comparePhaseOutputs(t, fmt.Sprintf("chunk=%d", chunk), want, got)
		})
	}
	t.Run("production spans (32, sustained 128)", func(t *testing.T) {
		baselineBefore, sustainedBefore, chronicBefore := baselineRangeFallbacks.Load(), sustainedRangeFallbacks.Load(), chronicRangeFallbacks.Load()
		got := arm(phaseConfig{chunk: 32, sustained: 128, derivedRange: true, chronicBatched: true})
		comparePhaseOutputs(t, "production spans", want, got)
		// A silent fallback to the per-date writers would make the comparison
		// vacuous: the range writers must have done the work themselves.
		if n := baselineRangeFallbacks.Load() - baselineBefore; n != 0 {
			t.Errorf("baseline range writer fell back to the per-date path %d times", n)
		}
		if n := sustainedRangeFallbacks.Load() - sustainedBefore; n != 0 {
			t.Errorf("sustained range writer fell back to the per-date path %d times", n)
		}
		if n := chronicRangeFallbacks.Load() - chronicBefore; n != 0 {
			t.Errorf("chronic range writer fell back to the per-date path %d times", n)
		}
	})
}

// TestRepairHistoricalDependenciesChunksMatchPerDate does the same for the
// dirty-date runner over a range that crosses the autumn DST change.
func TestRepairHistoricalDependenciesChunksMatchPerDate(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-12-31"
	today := time.Date(2024, 12, 31, 0, 0, 0, 0, time.UTC)
	affected := []string{"2024-09-12", "2024-10-30"}
	arm := func(cfg phaseConfig) map[string][]string {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		runFullMaintenance(t, db) // shared starting state, new code
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		for _, q := range []string{
			`UPDATE daily_scores SET readiness = NULL, score_version = NULL WHERE date >= '2024-08-01'`,
			`DELETE FROM target_snapshots WHERE date >= '2024-08-01'`,
			`DELETE FROM feature_snapshots WHERE date >= '2024-08-01'`,
			`DELETE FROM naive_baselines WHERE date >= '2024-08-01'`,
			`DELETE FROM energy_snapshots WHERE date >= '2024-08-01' AND 'backfilled'=ANY(flags)`,
			`DELETE FROM hdbt_decision_inputs`,
		} {
			if _, err := db.pool.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		defer cfg.apply()()
		if err := db.RepairHistoricalDependencies(ctx, affected, "Europe/Belgrade", today); err != nil {
			t.Fatal(err)
		}
		return phaseOutputs(t, db)
	}
	want := arm(legacyPhases)
	for _, chunk := range []int{1, 7, 32} {
		t.Run(fmt.Sprintf("chunk=%d", chunk), func(t *testing.T) {
			got := arm(phaseConfig{chunk: chunk, derivedRange: true, chronicBatched: true})
			comparePhaseOutputs(t, fmt.Sprintf("repair chunk=%d", chunk), want, got)
		})
	}
}

// TestMaintenanceUnitSpans pins the unit boundaries the journal cursor follows:
// it advances to last+1 only after the unit commits, so a crashed unit is redone
// whole (every phase writes idempotent upserts).
func TestMaintenanceUnitSpans(t *testing.T) {
	last, timeout, err := maintenanceUnitEnd("recovery", "2024-03-01", "2024-12-31")
	if err != nil || last != "2024-04-01" || timeout != 3*time.Minute {
		t.Fatalf("recovery unit = %s %v %v", last, timeout, err)
	}
	if last, _, _ = maintenanceUnitEnd("derived", "2024-12-20", "2024-12-31"); last != "2024-12-31" {
		t.Fatalf("clamp to through: %s", last)
	}
	if last, timeout, _ = maintenanceUnitEnd("sustained", "2024-03-01", "2024-12-31"); last != "2024-07-06" || timeout != maintenanceChunkTimeout {
		t.Fatalf("sustained unit is 128 dates: %s %v", last, timeout)
	}
	if maintenanceSmallerSpan(128) != 8 {
		t.Fatal("sustained steps down 128 -> 8 -> 1")
	}
}

func TestMaintenanceRollbackRetryLadder(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{pgx.ErrTxCommitRollback, true},
		{fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: "40001"}), true},
		{&pgconn.PgError{Code: "40P01"}, true},
		{&pgconn.PgError{Code: "08007"}, false},
		{&pgconn.PgError{Code: "08006"}, false},
		{&pgconn.PgError{Code: "40003"}, false},
		{context.DeadlineExceeded, false},
		{fmt.Errorf("boom"), false},
	} {
		if got := maintenanceRollbackConfirmed(tc.err); got != tc.want {
			t.Errorf("maintenanceRollbackConfirmed(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
	if maintenanceSmallerSpan(32) != 8 || maintenanceSmallerSpan(8) != 1 || maintenanceSmallerSpan(1) != 0 {
		t.Fatal("ladder is not 32 -> 8 -> 1")
	}
	if maintenanceRollbackConfirmed(fmt.Errorf("%w: %v", errChronicCommitUnknown, &pgconn.PgError{Code: "40001"})) ||
		maintenanceRollbackConfirmed(fmt.Errorf("%w: x (after: %w)", errBaselineCommitUnknown, &pgconn.PgError{Code: "40001"})) {
		t.Fatal("an unknown commit outcome must never be retried")
	}
	if n := daysBetween("2024-03-30", "2024-04-02"); n != 4 {
		t.Fatalf("daysBetween = %d", n)
	}
	last, _, _ := maintenanceUnitEndCapped("recovery", "2024-03-01", "2024-12-31", 8)
	if last != "2024-03-08" {
		t.Fatalf("capped unit ends %s", last)
	}
}

// A serialization failure on the first chunk's writes rolls the unit back; the
// runner retries the same dates as smaller units and the output matches the
// per-date oracle.
func TestMaintenanceRunnerRetriesSmallerAfterRollback(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	const from, to = "2024-01-01", "2024-03-31"
	arm := func(fault bool) map[string][]string {
		db, cleanup := testDB(t)
		defer cleanup()
		seedPhaseChunkFixture(t, db, from, to)
		ctx := context.Background()
		if fault {
			// Fails the first passive write at or after 2024-02-10 with a
			// serialization failure, once. A sequence is not rolled back with
			// the failed transaction, so it remembers that the fault fired.
			for _, q := range []string{
				`create sequence t5_fault_seq`,
				`create or replace function t5_fault() returns trigger language plpgsql as $$ begin
					if new.sub_score = 'passive_efficiency' and new.date >= '2024-02-10' then
						if nextval('t5_fault_seq') = 1 then
							raise exception 'injected' using errcode = '40001';
						end if;
					end if;
					return new;
				end $$`,
				`create trigger t5_fault before insert on target_snapshots for each row execute function t5_fault()`,
			} {
				if _, err := db.pool.Exec(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			defer func() {
				for _, q := range []string{`drop trigger if exists t5_fault on target_snapshots`, `drop function if exists t5_fault()`, `drop sequence if exists t5_fault_seq`} {
					_, _ = db.pool.Exec(ctx, q)
				}
			}()
		}
		runFullMaintenance(t, db)
		if fault {
			var calls int
			if err := db.pool.QueryRow(ctx, `select last_value from t5_fault_seq`).Scan(&calls); err != nil || calls < 2 {
				t.Fatalf("fault did not fire and retry: %d %v", calls, err)
			}
		}
		return phaseOutputs(t, db)
	}
	want := arm(false)
	got := arm(true)
	comparePhaseOutputs(t, "after rollback retry", want, got)
}

// TestMaintenancePhaseMeasure compares statements, transactions and wall time per
// phase on a 2.5 year fixture. Opt-in: HEALTH_BENCH_PHASES=1.
func TestMaintenancePhaseMeasure(t *testing.T) {
	if os.Getenv("HEALTH_BENCH_PHASES") != "1" {
		t.Skip("set HEALTH_BENCH_PHASES=1")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	const from, to = "2024-01-01", "2026-06-30"
	loc := seedPhaseChunkFixture(t, db, from, to)
	runFullMaintenance(t, db)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	if _, err := db.pool.Exec(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	phases := []string{"recovery", "passive", "acute", "chronic", "derived"}
	run := func(cfg phaseConfig) (map[string]time.Duration, map[string]int64, map[string]int, map[string][]string) {
		defer cfg.apply()()
		wall, stmts, units := map[string]time.Duration{}, map[string]int64{}, map[string]int{}
		counter := &baselineStmtCounter{}
		counted := &DB{pool: &baselineCountPool{storagePool: db.pool, c: counter}}
		for _, phase := range phases {
			before := counter.n.Load()
			start := time.Now()
			for date := from; date <= to; units[phase]++ {
				last, _, _ := maintenanceUnitEnd(phase, date, to)
				d, l := date, last
				if err := counted.runCacheTransaction(ctx, func(unit *DB) error {
					return unit.runMaintenanceUnit(ctx, phase, d, l, "Europe/Belgrade", loc, from, to)
				}); err != nil {
					t.Fatalf("%s %s: %v", phase, date, err)
				}
				date, _ = addDay(last)
			}
			wall[phase], stmts[phase] = time.Since(start), counter.n.Load()-before
		}
		return wall, stmts, units, phaseOutputs(t, db)
	}
	oldWall, oldStmts, oldUnits, want := run(legacyPhases)
	newWall, newStmts, newUnits, got := run(phaseConfig{chunk: 32, derivedRange: true, chronicBatched: true})
	comparePhaseOutputs(t, "bench", want, got)
	for _, p := range phases {
		t.Logf("%-9s old: %7d stmts %5d txns %9v | new: %7d stmts %4d txns %9v", p,
			oldStmts[p], oldUnits[p], oldWall[p].Round(time.Millisecond), newStmts[p], newUnits[p], newWall[p].Round(time.Millisecond))
	}
}
