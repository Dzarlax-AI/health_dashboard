package storage

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestIsBeforeEarliestPlausibleHealthDateOnlyJudgesRealDates(t *testing.T) {
	cases := map[string]bool{
		"1970-01-01":       true,
		"1999-12-31 23:00": true,
		"2000-01-01":       false,
		"1bad-input":       false,
		"1999-02-30":       false,
		"1999-13-01":       false,
		"19990101xx":       false,
		"":                 false,
	}
	for in, want := range cases {
		if got := IsBeforeEarliestPlausibleHealthDate(in); got != want {
			t.Errorf("%q: got %v want %v", in, got, want)
		}
	}
	// Malformed point dates keep their previous behaviour: they are stored.
	kept := dropImplausiblePoints([]MetricPoint{
		{MetricName: "heart_rate", Date: "1bad-input"},
		{MetricName: "heart_rate", Date: "1999-02-30 10:00:00 +0000"},
		{MetricName: "heart_rate", Date: "1970-01-01 00:00:00 +0000"},
	}, "test")
	if len(kept) != 2 {
		t.Fatalf("kept %v, want only the epoch point dropped", kept)
	}
}

func TestStaleTargetWithOnlyEpochDataSettlesAndSecondRunWritesNothing(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var receipt int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO health_records (content_type, payload) VALUES ('application/json', '{}') RETURNING id`).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source)
		VALUES ($1, 'active_energy', 'kcal', '1970-01-01 00:00:00 +0000', 1, 'Watch')`, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.withCacheMaintenanceTx(ctx, func(_ pgx.Tx, state *CacheMaintenanceState) error {
		state.TargetIdentity = "stale-calculation-identity"
		state.Phase = CacheMaintenancePhaseBaseline
		state.FromDate = "1970-01-01"
		state.NextDate = "1970-01-05"
		state.EndDate = "2000-01-04"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	finish := func([]string) error { return nil }
	if err := db.RunCacheMaintenance(ctx, "UTC", finish); err != nil {
		t.Fatalf("first run: %v", err)
	}
	first, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first.TargetIdentity != "" || first.Phase != "" || first.FromDate != "" || first.NextDate != "" || first.EndDate != "" {
		t.Fatalf("stale target not settled: %#v", first)
	}
	rawRow := func() (string, string) {
		var value, updated string
		if err := db.pool.QueryRow(ctx, `SELECT value, updated_at FROM settings WHERE key = $1`, cacheMaintenanceSettingKey).Scan(&value, &updated); err != nil {
			t.Fatal(err)
		}
		return value, updated
	}
	firstValue, firstUpdated := rawRow()
	if err := db.RunCacheMaintenance(ctx, "UTC", finish); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if secondValue, secondUpdated := rawRow(); secondValue != firstValue || secondUpdated != firstUpdated {
		t.Fatalf("second run wrote the journal row: updated_at %s -> %s", firstUpdated, secondUpdated)
	}
	second, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("second run changed the journal:\nfirst  %#v\nsecond %#v", first, second)
	}
}
