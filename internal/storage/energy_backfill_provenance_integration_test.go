package storage

import (
	"context"
	"testing"
	"time"
)

// Observed energy snapshots are immutable evidence. These tests pin that a
// historical backfill (the code path shared by cmd/energy_backfill and the
// admin Energy backfill endpoint) never alters an observed row, even when it
// occupies the 23:55 EOD bucket the backfill writes to, while synthetic rows
// and live same-bucket observed updates keep their existing behaviour.

const observedEnergyFixtureComputedAt = "2026-01-02T03:04:05Z"

type energyProvenanceFixture struct {
	today         time.Time
	observedDate  string // has observed 12:30 and 23:55 rows
	observedDate2 string // has an observed 23:55 row
	syntheticDate string // has a stale synthetic 23:55 row
	from, to      string
}

func seedEnergyProvenanceFixture(t *testing.T, ctx context.Context, db *DB) energyProvenanceFixture {
	t.Helper()
	today := time.Now().UTC().Truncate(24 * time.Hour)
	f := energyProvenanceFixture{
		today:         today,
		observedDate:  today.AddDate(0, 0, -3).Format(isoDate),
		observedDate2: today.AddDate(0, 0, -5).Format(isoDate),
		syntheticDate: today.AddDate(0, 0, -2).Format(isoDate),
		from:          today.AddDate(0, 0, -8).Format(isoDate),
		to:            today.AddDate(0, 0, -1).Format(isoDate),
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO daily_scores (date, hrv_avg, rhr_avg, sleep_total, sleep_deep, sleep_rem, sleep_core, sleep_awake, steps, exercise_min, calories, sustained_hr_load, stress_flags)
		SELECT d::date::text, 52 + (extract(doy from d)::int % 9), 54 + (extract(doy from d)::int % 5),
		       7.1, 1.3, 1.7, 3.8, 0.3, 7000, 35, 500, 0, '{}'
		  FROM generate_series($1::date - 55, $1::date, interval '1 day') AS d
	`, today.Format(isoDate)); err != nil {
		t.Fatalf("seed daily scores: %v", err)
	}
	if err := db.UpsertSourceEpoch(SourceEpoch{EpochID: InitialSourceEpoch, StartDate: "2014-01-01", Kind: SourceEpochKindIngest, DetectedBy: DetectedByManual, Confirmed: true}); err != nil {
		t.Fatalf("seed initial source epoch: %v", err)
	}
	db.EnsureEnergySnapshotsTable()
	for _, row := range []struct {
		date, clock string
		bank        int
		flags       []string
	}{
		{f.observedDate, "12:30", 61, []string{}},
		{f.observedDate, "23:55", 47, []string{"energy_stale"}},
		{f.observedDate2, "23:55", 33, []string{}},
		{f.syntheticDate, "23:55", 999, []string{"backfilled"}},
	} {
		ts, err := time.ParseInLocation("2006-01-02 15:04", row.date+" "+row.clock, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO energy_snapshots
			(ts_bucket,date,bank,drain_delta,restore_delta,formula_version,components,flags,computed_at)
			VALUES ($1,$2,$3,-7,4,2,'{"observed_marker":1.5}',$4,$5)`,
			ts, row.date, row.bank, row.flags, observedEnergyFixtureComputedAt); err != nil {
			t.Fatalf("seed energy snapshot %s %s: %v", row.date, row.clock, err)
		}
	}
	return f
}

// observedEnergyDigest captures every column of every observed row,
// computed_at included, so any write to one of them is detected.
func observedEnergyDigest(t *testing.T, ctx context.Context, db *DB) string {
	t.Helper()
	var digest string
	if err := db.pool.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(e) ORDER BY e.ts_bucket), '[]'::jsonb)::text
		FROM energy_snapshots e WHERE ('backfilled' = ANY(e.flags)) IS NOT TRUE`).Scan(&digest); err != nil {
		t.Fatalf("digest observed energy snapshots: %v", err)
	}
	return digest
}

func syntheticEnergyBank(t *testing.T, ctx context.Context, db *DB, date string) (int, bool) {
	t.Helper()
	var bank int
	var fresh bool
	if err := db.pool.QueryRow(ctx, `SELECT bank, computed_at > $2::timestamptz FROM energy_snapshots
		WHERE date=$1 AND 'backfilled' = ANY(flags)`, date, observedEnergyFixtureComputedAt).Scan(&bank, &fresh); err != nil {
		t.Fatalf("read synthetic energy row %s: %v", date, err)
	}
	return bank, fresh
}

func TestEnergyBackfillNeverAltersObservedSnapshots(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	f := seedEnergyProvenanceFixture(t, ctx, db)
	wantObserved := observedEnergyDigest(t, ctx, db)

	// Same call cmd/energy_backfill and runBackfillJob make (dryRun=false),
	// twice to cover idempotent reruns.
	for run := 1; run <= 2; run++ {
		p, err := db.BackfillEnergyRange(ctx, "UTC", f.from, f.to, false, nil)
		if err != nil {
			t.Fatalf("run %d: backfill: %v", run, err)
		}
		// 8 days: 6 free or synthetic EOD buckets are written; the 2 observed
		// 23:55 buckets are preserved and must not be tallied as written.
		if p.Total != 8 || p.Done != 8 || p.OK != 6 || p.Preserved != 2 || p.Skipped != 0 || p.Errors != 0 {
			t.Fatalf("run %d: progress = %+v, want total=8 done=8 ok=6 preserved=2 skipped=0 errors=0", run, p)
		}
		if dry, err := db.BackfillEnergyRange(ctx, "UTC", f.from, f.to, true, nil); err != nil || dry.OK != 8 || dry.Preserved != 0 {
			t.Fatalf("run %d: dry-run estimate = %+v err=%v, want ok=8 (estimate) preserved=0", run, dry, err)
		}
		if got := observedEnergyDigest(t, ctx, db); got != wantObserved {
			t.Fatalf("run %d: observed snapshots changed: %s", run, firstJSONDifference(wantObserved, got))
		}
	}

	// Synthetic rows are still created for free EOD buckets and the stale
	// synthetic row is replaced by the newer synthetic computation.
	if bank, fresh := syntheticEnergyBank(t, ctx, db, f.syntheticDate); bank == 999 || !fresh {
		t.Fatalf("synthetic row %s not replaced: bank=%d fresh=%v", f.syntheticDate, bank, fresh)
	}
	var created int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM energy_snapshots
		WHERE date BETWEEN $1 AND $2 AND 'backfilled' = ANY(flags)`, f.from, f.to).Scan(&created); err != nil {
		t.Fatal(err)
	}
	if want := 8 - 2; created != want { // 8 days minus the two observed 23:55 buckets
		t.Fatalf("synthetic EOD rows in range = %d, want %d", created, want)
	}
}

func TestEnergySnapshotWriteProvenanceRule(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	f := seedEnergyProvenanceFixture(t, ctx, db)
	wantObserved := observedEnergyDigest(t, ctx, db)
	eod := func(date string) time.Time {
		ts, err := time.ParseInLocation("2006-01-02 15:04", date+" 23:55", time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		return ts
	}

	// Direct synthetic write at the chokepoint cannot replace an observed row.
	synthetic := BankResult{Bank: 5, FormulaVersion: 2, Flags: []string{"backfilled"}, Components: map[string]float64{"x": 1}}
	if err := db.UpsertEnergySnapshotAt(ctx, "UTC", eod(f.observedDate), synthetic); err != nil {
		t.Fatal(err)
	}
	if got := observedEnergyDigest(t, ctx, db); got != wantObserved {
		t.Fatalf("synthetic write altered observed row: %s", firstJSONDifference(wantObserved, got))
	}

	// Maintenance repair path is unchanged: it preserves observed buckets
	// and replaces synthetic ones.
	if err := db.repairHistoricalEnergyDate(ctx, f.observedDate, "UTC"); err != nil {
		t.Fatal(err)
	}
	if err := db.repairHistoricalEnergyDate(ctx, f.syntheticDate, "UTC"); err != nil {
		t.Fatal(err)
	}
	if got := observedEnergyDigest(t, ctx, db); got != wantObserved {
		t.Fatalf("maintenance altered observed row: %s", firstJSONDifference(wantObserved, got))
	}
	if bank, fresh := syntheticEnergyBank(t, ctx, db, f.syntheticDate); bank == 999 || !fresh {
		t.Fatalf("maintenance did not replace synthetic row: bank=%d fresh=%v", bank, fresh)
	}

	// Live observed writes keep last-write-wins in their own bucket.
	loc := time.UTC
	liveTS := f.today.Add(10*time.Hour + 2*time.Minute)
	for _, bank := range []int{40, 41} {
		if err := db.writeEnergySnapshotAt(ctx, loc, liveTS, BankResult{Bank: bank, FormulaVersion: 2}, true); err != nil {
			t.Fatal(err)
		}
	}
	var liveBank int
	if err := db.pool.QueryRow(ctx, `SELECT bank FROM energy_snapshots WHERE ts_bucket=$1`, liveTS.Truncate(5*time.Minute)).Scan(&liveBank); err != nil {
		t.Fatal(err)
	}
	if liveBank != 41 {
		t.Fatalf("live same-bucket update bank = %d, want 41", liveBank)
	}

	// An observed write still supersedes a synthetic estimate in its bucket.
	if err := db.writeEnergySnapshotAt(ctx, loc, eod(f.syntheticDate), BankResult{Bank: 77, FormulaVersion: 2}, true); err != nil {
		t.Fatal(err)
	}
	var bank int
	var backfilled bool
	if err := db.pool.QueryRow(ctx, `SELECT bank, 'backfilled' = ANY(flags) FROM energy_snapshots WHERE ts_bucket=$1`, eod(f.syntheticDate)).Scan(&bank, &backfilled); err != nil {
		t.Fatal(err)
	}
	if bank != 77 || backfilled {
		t.Fatalf("observed write over synthetic row: bank=%d backfilled=%v, want 77/false", bank, backfilled)
	}
}
