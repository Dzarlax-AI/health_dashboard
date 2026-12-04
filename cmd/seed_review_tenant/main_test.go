package main

import (
	"context"
	"testing"
	"time"

	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

// The seeder must copy the exact 23:55 local EOD bucket into daily_scores
// regardless of provenance: an observed EOD row wins over backfill, and a
// midday snapshot of the same date must never be selected.
func TestSyncDailyEnergySnapshotsUsesExactEODBucketRegardlessOfProvenance(t *testing.T) {
	dsn := testdb.DSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	bootstrap, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer bootstrap.Close()
	schema := testdb.SchemaName("seed_energy_eod")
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
	db.EnsureEnergySnapshotsTable()

	const tz = "Europe/Belgrade"
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"2026-03-10", "2026-03-11", "2026-03-12", "2026-03-13"} {
		if _, err := pool.Exec(ctx, `INSERT INTO daily_scores (date) VALUES ($1)`, d); err != nil {
			t.Fatal(err)
		}
	}
	at := func(date, clock string) time.Time {
		ts, err := time.ParseInLocation("2006-01-02 15:04", date+" "+clock, loc)
		if err != nil {
			t.Fatal(err)
		}
		return ts
	}
	for _, row := range []struct {
		date, clock string
		bank        int
		flags       []string
	}{
		{"2026-03-10", "12:30", 90, []string{}},              // midday observation
		{"2026-03-10", "23:55", 30, []string{}},              // observed EOD wins
		{"2026-03-11", "23:55", 55, []string{"backfilled"}},  // synthetic EOD
		{"2026-03-11", "23:50", 10, []string{}},              // near-miss bucket
		{"2026-03-12", "08:00", 77, []string{"backfilled"}},  // no EOD bucket at all
		{"2026-03-13", "23:55", 0, []string{"energy_stale"}}, // stale EOD must not project
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO energy_snapshots
			(ts_bucket,date,bank,drain_delta,restore_delta,formula_version,components,flags,computed_at)
			VALUES ($1,$2,$3,5,0,2,'{}',$4,NOW())`, at(row.date, row.clock), row.date, row.bank, row.flags); err != nil {
			t.Fatal(err)
		}
	}

	if err := syncDailyEnergySnapshots(ctx, pool, tz, "2026-03-10", "2026-03-13"); err != nil {
		t.Fatal(err)
	}
	for date, want := range map[string]int{"2026-03-10": 30, "2026-03-11": 55} {
		var eod int
		if err := pool.QueryRow(ctx, `SELECT energy_eod_current FROM daily_scores WHERE date=$1`, date).Scan(&eod); err != nil {
			t.Fatalf("%s: %v", date, err)
		}
		if eod != want {
			t.Fatalf("%s energy_eod_current = %d, want %d", date, eod, want)
		}
	}
	for _, date := range []string{"2026-03-12", "2026-03-13"} {
		var eod *int
		var verdict *string
		if err := pool.QueryRow(ctx, `SELECT energy_eod_current, energy_verdict FROM daily_scores WHERE date=$1`, date).Scan(&eod, &verdict); err != nil {
			t.Fatal(err)
		}
		if eod != nil || verdict != nil {
			t.Fatalf("%s must have no projected energy (no EOD bucket / stale), got eod=%v verdict=%v", date, eod, verdict)
		}
	}
}

// When a DST change repeats the last hour of a day, the seeder must use the
// exact instant the historical writer chose, not another occurrence of 23:55.
func TestSyncDailyEnergySnapshotsUsesWriterBucketWhenLastHourRepeats(t *testing.T) {
	dsn := testdb.DSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	bootstrap, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer bootstrap.Close()
	schema := testdb.SchemaName("seed_energy_dst")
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
	db.EnsureEnergySnapshotsTable()

	const tz, date = "America/Santiago", "2026-04-04"
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	chosen, err := storage.HistoricalEnergyBucket(date, loc)
	if err != nil {
		t.Fatal(err)
	}
	// 23:55 occurs twice on this date; the other occurrence is an hour away.
	other := chosen.Add(time.Hour)
	if o2 := chosen.Add(-time.Hour); o2.In(loc).Format("15:04") == "23:55" {
		other = o2
	}
	if other.In(loc).Format("15:04 2006-01-02") != "23:55 "+date {
		t.Fatalf("fixture: %s is not a repeated 23:55 occurrence", other)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO daily_scores (date) VALUES ($1)`, date); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		ts   time.Time
		bank int
	}{{chosen, 66}, {other, 22}} {
		if _, err := pool.Exec(ctx, `INSERT INTO energy_snapshots
			(ts_bucket,date,bank,drain_delta,restore_delta,formula_version,components,flags,computed_at)
			VALUES ($1,$2,$3,5,0,2,'{}','{}',NOW())`, row.ts, date, row.bank); err != nil {
			t.Fatal(err)
		}
	}
	if err := syncDailyEnergySnapshots(ctx, pool, tz, date, date); err != nil {
		t.Fatal(err)
	}
	var eod int
	if err := pool.QueryRow(ctx, `SELECT energy_eod_current FROM daily_scores WHERE date=$1`, date).Scan(&eod); err != nil {
		t.Fatal(err)
	}
	if eod != 66 {
		t.Fatalf("energy_eod_current = %d, want 66 (writer's bucket %s)", eod, chosen.UTC())
	}
}
