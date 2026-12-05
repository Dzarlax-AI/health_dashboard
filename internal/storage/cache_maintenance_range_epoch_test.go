package storage

import (
	"testing"
)

func TestIsBeforeEarliestPlausibleHealthDate(t *testing.T) {
	cases := map[string]bool{
		"1970-01-01T00:00:00Z":      true,
		"1999-12-31 23:59:59 +0100": true,
		"2000-01-01":                false,
		"2015-03-04 08:00:00 +0100": false,
		"":                          false,
		"garbage":                   false,
	}
	for in, want := range cases {
		if got := IsBeforeEarliestPlausibleHealthDate(in); got != want {
			t.Errorf("%q: got %v want %v", in, got, want)
		}
	}
}

func TestCacheMaintenanceDateRangeIgnoresEpochDates(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()

	var receipt int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO health_records (content_type, payload) VALUES ('application/json', '{}') RETURNING id`).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	insert := func(date string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source)
			VALUES ($1, 'active_energy', 'kcal', $2, 1, 'Watch')`, receipt, date); err != nil {
			t.Fatal(err)
		}
	}

	insert("1970-01-01 00:00:00 +0000")
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date) VALUES ('1970-01-01')`); err != nil {
		t.Fatal(err)
	}
	if _, _, empty, err := db.CacheMaintenanceDateRange(ctx); err != nil || !empty {
		t.Fatalf("only epoch rows: empty=%v err=%v, want empty", empty, err)
	}

	insert("2015-06-01 08:00:00 +0200")
	insert("2026-01-15 09:00:00 +0100")
	from, to, empty, err := db.CacheMaintenanceDateRange(ctx)
	if err != nil || empty {
		t.Fatalf("empty=%v err=%v", empty, err)
	}
	if from != "2015-06-01" || to != "2026-01-15" {
		t.Fatalf("range %s..%s, want 2015-06-01..2026-01-15", from, to)
	}

	// A malformed stored date is not judged by the cutoff: it still bounds
	// the range, so BeginCacheMaintenance rejects it exactly as on main.
	insert("1bad")
	from, _, empty, err = db.CacheMaintenanceDateRange(ctx)
	if err != nil || empty || from != "1bad" {
		t.Fatalf("malformed row: from=%q empty=%v err=%v, want from=1bad", from, empty, err)
	}
	if _, err := db.BeginCacheMaintenance(ctx, from, "2026-01-15"); err == nil {
		t.Fatal("BeginCacheMaintenance accepted a malformed range start")
	}
}
