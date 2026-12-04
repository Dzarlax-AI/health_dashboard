package main

import (
	"context"
	"os"
	"testing"
	"time"
)

// Requires a disposable PostgreSQL: HEALTH_DB_TESTS=1 READINESS_TEST_DSN=...
func TestLoadIntoDisposableDB(t *testing.T) {
	dsn := os.Getenv("READINESS_TEST_DSN")
	if os.Getenv("HEALTH_DB_TESTS") != "1" || dsn == "" {
		t.Skip("set HEALTH_DB_TESTS=1 and READINESS_TEST_DSN")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cfg := config{dbURL: dsn, username: defaultUsername, schema: defaultSchema, password: defaultPassword,
		days: 60, anchor: "2026-11-01", tz: defaultTZ, density: "prod", seed: 4, lateFrac: 0.05, reset: true}
	gen, err := buildGen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHasher()
	for i := 0; i < gen.Days; i++ {
		gen.GenerateDay(i, h.Add)
	}
	want := h.Rows

	if err := ensureTenant(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	pool, err := openSchemaPool(ctx, dsn, cfg.schema)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	for run := 0; run < 2; run++ { // second pass proves reset+reload is idempotent
		if _, err := pool.Exec(ctx, `DELETE FROM metric_points WHERE source LIKE 'BenchSeed%'`); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM health_records WHERE automation_name = $1`, recordName); err != nil {
			t.Fatal(err)
		}
		if err := load(ctx, pool, gen); err != nil {
			t.Fatal(err)
		}
		var n, late, orphan int
		if err := pool.QueryRow(ctx, `
			SELECT count(*),
			       count(*) FILTER (WHERE mp.received_at::date - substr(mp.date,1,10)::date >= 2),
			       count(*) FILTER (WHERE hr.id IS NULL)
			FROM metric_points mp LEFT JOIN health_records hr ON hr.id = mp.health_record_id
			WHERE mp.source LIKE 'BenchSeed%'`).Scan(&n, &late, &orphan); err != nil {
			t.Fatal(err)
		}
		if n != want || orphan != 0 || late == 0 {
			t.Fatalf("run %d: rows=%d want %d late=%d orphan=%d", run, n, want, late, orphan)
		}
	}
}
