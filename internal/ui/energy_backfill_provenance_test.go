package ui

import (
	"context"
	"testing"
	"time"

	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

// The admin Energy backfill job must never alter an observed snapshot, even
// one occupying the 23:55 EOD bucket the backfill writes to.
func TestAdminEnergyBackfillJobPreservesObservedSnapshots(t *testing.T) {
	dsn := testdb.DSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	bootstrap, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer bootstrap.Close()
	schema := testdb.SchemaName("energy_backfill_ui")
	if err := testdb.CreateSchema(ctx, bootstrap, schema); err != nil {
		t.Fatal(err)
	}
	defer testdb.DropSchema(context.Background(), bootstrap, schema)
	pool, err := testdb.NewPool(ctx, dsn, schema)
	if err != nil {
		t.Fatal(err)
	}
	db := storage.NewFromPool(pool)
	defer db.Close()
	if err := db.EnsureAllTables(); err != nil {
		t.Fatalf("EnsureAllTables: %v", err)
	}
	if err := db.MigrateSchemaContract(); err != nil {
		t.Fatalf("MigrateSchemaContract: %v", err)
	}
	if err := db.UpsertSourceEpoch(storage.SourceEpoch{EpochID: storage.InitialSourceEpoch, StartDate: "2014-01-01", Kind: storage.SourceEpochKindIngest, DetectedBy: storage.DetectedByManual, Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	db.EnsureEnergySnapshotsTable()

	today := time.Now().UTC().Truncate(24 * time.Hour)
	if _, err := pool.Exec(ctx, `
		INSERT INTO daily_scores (date, hrv_avg, rhr_avg, sleep_total, sleep_deep, sleep_rem, sleep_core, sleep_awake, steps, exercise_min, calories, sustained_hr_load, stress_flags)
		SELECT d::date::text, 52 + (extract(doy from d)::int % 9), 54 + (extract(doy from d)::int % 5),
		       7.1, 1.3, 1.7, 3.8, 0.3, 7000, 35, 500, 0, '{}'
		  FROM generate_series($1::date - 55, $1::date, interval '1 day') AS d`, today.Format(time.DateOnly)); err != nil {
		t.Fatal(err)
	}
	observedDate := today.AddDate(0, 0, -3)
	syntheticDate := today.AddDate(0, 0, -2).Format(time.DateOnly)
	for _, row := range []struct {
		ts    time.Time
		date  string
		bank  int
		flags []string
	}{
		{observedDate.Add(12*time.Hour + 30*time.Minute), observedDate.Format(time.DateOnly), 61, []string{}},
		{observedDate.Add(23*time.Hour + 55*time.Minute), observedDate.Format(time.DateOnly), 47, []string{"energy_stale"}},
		{today.AddDate(0, 0, -2).Add(23*time.Hour + 55*time.Minute), syntheticDate, 999, []string{"backfilled"}},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO energy_snapshots
			(ts_bucket,date,bank,drain_delta,restore_delta,formula_version,components,flags,computed_at)
			VALUES ($1,$2,$3,-7,4,2,'{"observed_marker":1.5}',$4,'2026-01-02T03:04:05Z')`,
			row.ts, row.date, row.bank, row.flags); err != nil {
			t.Fatal(err)
		}
	}
	digest := func() string {
		var out string
		if err := pool.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(e) ORDER BY e.ts_bucket), '[]'::jsonb)::text
			FROM energy_snapshots e WHERE ('backfilled' = ANY(e.flags)) IS NOT TRUE`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := digest()
	from := today.AddDate(0, 0, -8).Format(time.DateOnly)
	to := today.AddDate(0, 0, -1).Format(time.DateOnly)
	for run := 1; run <= 2; run++ {
		job := &energyBackfillJob{running: true, startedAt: time.Now()}
		runBackfillJob(db, schema, "UTC", from, to, job)
		// 8 days: 7 written, 1 observed 23:55 bucket preserved (not "written").
		if p := job.progress; job.err != "" || p.Total != 8 || p.Done != 8 || p.OK != 7 || p.Preserved != 1 || p.Skipped != 0 || p.Errors != 0 {
			t.Fatalf("run %d: job err=%q progress=%+v, want total=8 done=8 ok=7 preserved=1 skipped=0 errors=0", run, job.err, job.progress)
		}
		if got := digest(); got != want {
			t.Fatalf("run %d: observed snapshots changed\nwant %s\ngot  %s", run, want, got)
		}
	}
	var bank int
	if err := pool.QueryRow(ctx, `SELECT bank FROM energy_snapshots WHERE date=$1 AND 'backfilled' = ANY(flags)`, syntheticDate).Scan(&bank); err != nil {
		t.Fatal(err)
	}
	if bank == 999 {
		t.Fatal("stale synthetic row was not replaced by the admin backfill")
	}
}
