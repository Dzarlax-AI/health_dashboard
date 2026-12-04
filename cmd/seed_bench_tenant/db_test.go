package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"health-receiver/internal/storage"
)

// DB tests need a PostgreSQL superuser DSN:
//
//	HEALTH_DB_TESTS=1 READINESS_TEST_DSN=postgres://postgres@127.0.0.1:55434/postgres?sslmode=disable
//
// Every test creates (and drops) its own health_bench_t<random> database.
func adminDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("READINESS_TEST_DSN")
	if os.Getenv("HEALTH_DB_TESTS") != "1" || dsn == "" {
		t.Skip("set HEALTH_DB_TESTS=1 and READINESS_TEST_DSN")
	}
	return dsn
}

func newBenchName(t *testing.T) string {
	return fmt.Sprintf("health_bench_t%08x", rand.Uint32())
}

func dsnFor(t *testing.T, admin, db string) string {
	d, err := withDatabase(admin, db)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func dropAtEnd(t *testing.T, admin, name string) {
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			return
		}
		defer c.Close(context.Background())
		c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+quoteIdent(name)+" WITH (FORCE)")
	})
}

func exists(t *testing.T, admin, name string) bool {
	c, err := pgx.Connect(context.Background(), admin)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	var ok bool
	if err := c.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname=$1)`, name).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func smallCfg(admin, name string, out *bytes.Buffer) config {
	return config{dsn: dsnFor(nil, admin, name), adminDSN: admin, createDB: true, days: 30, anchor: "2026-11-01",
		tz: defaultTZ, density: "prod", seed: 4, out: out}
}

func TestEndToEndSmallWindow(t *testing.T) {
	admin := adminDSN(t)
	name := newBenchName(t)
	dropAtEnd(t, admin, name)
	var out bytes.Buffer
	cfg := smallCfg(admin, name, &out)
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "password") && strings.Contains(out.String(), "=") {
		t.Fatalf("output may leak credentials:\n%s", out.String())
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, cfg.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	var marker int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM public.`+markerTable+` WHERE created_by=$1`, markerCreator).Scan(&marker); err != nil || marker != 1 {
		t.Fatalf("marker rows=%d err=%v", marker, err)
	}
	// Contract and deployment indexes exist.
	for _, idx := range []string{"idx_points_metric_instant", "idx_points_date", "idx_points_metric_date", "idx_points_quality_metric"} {
		var n int
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname=$1 AND indexname=$2`, defaultSchema, idx).Scan(&n); err != nil || n != 1 {
			t.Errorf("index %s missing (n=%d err=%v)", idx, n, err)
		}
	}
	// Receipts, provenance and quality come from the real importer.
	rows, err := conn.Query(ctx, `SELECT quality, origin, count(*) FROM `+defaultSchema+`.metric_points GROUP BY 1,2`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var q, o string
		var n int
		rows.Scan(&q, &o, &n)
		if q != "ok" || o != "apple_health_xml" {
			t.Errorf("unexpected quality/origin %q/%q (%d rows)", q, o, n)
		}
	}
	rows.Close()
	var recs, orphan int
	if err := conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM `+defaultSchema+`.health_records WHERE content_type LIKE 'apple-health-import%'),
		(SELECT count(*) FROM `+defaultSchema+`.metric_points mp LEFT JOIN `+defaultSchema+`.health_records hr ON hr.id=mp.health_record_id WHERE hr.id IS NULL)`).Scan(&recs, &orphan); err != nil || recs != 1 || orphan != 0 {
		t.Fatalf("receipts=%d orphans=%d err=%v", recs, orphan, err)
	}

	// Pinned canonical projection of what PostgreSQL stored (REAL precision,
	// origin, quality) over the first 3 days.
	prow, err := conn.Query(ctx, `SELECT metric_name, units, date, qty::float4::text, source, origin, quality FROM `+defaultSchema+`.metric_points
		WHERE date < '2026-10-05' ORDER BY metric_name, date, source`)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	n := 0
	for prow.Next() {
		var a, b, c, d, e, f, g string
		prow.Scan(&a, &b, &c, &d, &e, &f, &g)
		fmt.Fprintf(h, "%s|%s|%s|%s|%s|%s|%s\n", a, b, c, d, e, f, g)
		n++
	}
	prow.Close()
	got := fmt.Sprintf("points %d\nsha256 %s\n", n, hex.EncodeToString(h.Sum(nil)))
	const gpath = "testdata/golden_db_v2.txt"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		os.WriteFile(gpath, []byte(got), 0o644)
	}
	want, err := os.ReadFile(gpath)
	if err != nil || string(want) != got {
		t.Fatalf("stored projection golden mismatch (err=%v)\nwant %s\ngot %s", err, want, got)
	}

	// Build the caches the way production does after an import, then check
	// plausible daily aggregates.
	db, err := storage.NewWithSchema(ctx, cfg.dsn, defaultSchema)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.BackfillAggregates(true); err != nil {
		t.Fatalf("backfill aggregates: %v", err)
	}
	if err := db.BackfillScores(true); err != nil {
		t.Fatalf("backfill scores: %v", err)
	}
	srows, err := conn.Query(ctx, `SELECT date, sleep_total, steps FROM `+defaultSchema+`.daily_scores WHERE date >= '2026-10-08' ORDER BY date`)
	if err != nil {
		t.Fatal(err)
	}
	days, nilSleep := 0, 0
	for srows.Next() {
		var date string
		var sleep, steps *float64
		srows.Scan(&date, &sleep, &steps)
		days++
		if sleep == nil {
			nilSleep++ // source disagreement at a ring on/off boundary is withheld by the gate
		} else if *sleep < 5 || *sleep > 9.5 {
			t.Errorf("%s: sleep_total %.2f outside 5-9.5 h", date, *sleep)
		}
		if steps == nil || *steps < 1500 || *steps > 25000 {
			t.Errorf("%s: steps %v implausible", date, steps)
		}
	}
	srows.Close()
	if nilSleep*5 > days {
		t.Errorf("%d of %d days have no sleep_total", nilSleep, days)
	}
	if days < 15 {
		t.Fatalf("only %d daily_scores rows", days)
	}
}

func TestRefusesUnmarkedDatabase(t *testing.T) {
	admin := adminDSN(t)
	name := newBenchName(t)
	dropAtEnd(t, admin, name)
	ctx := context.Background()
	a, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	if _, err := a.Exec(ctx, "CREATE DATABASE "+quoteIdent(name)); err != nil {
		t.Fatal(err)
	}
	target := dsnFor(t, admin, name)
	c, err := pgx.Connect(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, `CREATE TABLE public.sentinel(v int); INSERT INTO public.sentinel VALUES (42)`); err != nil {
		t.Fatal(err)
	}
	for _, create := range []bool{false, true} {
		var out bytes.Buffer
		cfg := smallCfg(admin, name, &out)
		cfg.createDB = create
		err := run(cfg)
		if err == nil || !strings.Contains(err.Error(), "marker") {
			t.Fatalf("createDB=%v: want marker refusal, got %v", create, err)
		}
		var v int
		if err := c.QueryRow(ctx, `SELECT v FROM public.sentinel`).Scan(&v); err != nil || v != 42 {
			t.Fatalf("sentinel damaged: %v %v", v, err)
		}
		var n int
		c.QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname='health_registry'`).Scan(&n)
		if n != 0 {
			t.Fatal("registry schema was created in an unmarked database")
		}
	}
}

func TestRefusesForeignSchemaAndNonBenchName(t *testing.T) {
	admin := adminDSN(t)
	name := newBenchName(t)
	dropAtEnd(t, admin, name)
	var out bytes.Buffer
	if err := run(smallCfg(admin, name, &out)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	target := dsnFor(t, admin, name)
	c, _ := pgx.Connect(ctx, target)
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, `CREATE SCHEMA health_production_copy; CREATE TABLE health_production_copy.t(v int)`); err != nil {
		t.Fatal(err)
	}
	for _, create := range []bool{false, true} {
		cfg := smallCfg(admin, name, &out)
		cfg.createDB = create
		err := run(cfg)
		if err == nil || !strings.Contains(err.Error(), "foreign schemas") {
			t.Fatalf("createDB=%v: want foreign schema refusal, got %v", create, err)
		}
	}
	if !exists(t, admin, name) {
		t.Fatal("database with a foreign schema was dropped")
	}
	var n int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM health_production_copy.t`).Scan(&n); err != nil {
		t.Fatalf("foreign schema damaged: %v", err)
	}
	// An occupied marked tenant is rejected without --create-db.
	c.Exec(ctx, `DROP SCHEMA health_production_copy CASCADE`)
	cfg := smallCfg(admin, name, &out)
	cfg.createDB = false
	if err := run(cfg); err == nil || !strings.Contains(err.Error(), "already holds") {
		t.Fatalf("want occupied-tenant refusal, got %v", err)
	}
	// Non-bench database names never reach the database.
	cfg = smallCfg(admin, "health", &out)
	if err := run(cfg); err == nil || !strings.Contains(err.Error(), "name must match") {
		t.Fatalf("want name refusal, got %v", err)
	}
}

func TestMidLoadFailureLeavesNoHalfState(t *testing.T) {
	admin := adminDSN(t)
	name := newBenchName(t)
	dropAtEnd(t, admin, name)
	var out bytes.Buffer
	cfg := smallCfg(admin, name, &out)
	cfg.failAfterRecords = 5000
	if err := run(cfg); err == nil {
		t.Fatal("expected injected failure")
	}
	if exists(t, admin, name) {
		t.Fatal("failed load left a half-loaded bench database behind")
	}
	// A rerun against the same name succeeds from scratch.
	cfg.failAfterRecords = 0
	deadline := time.Now().Add(5 * time.Minute)
	_ = deadline
	if err := run(cfg); err != nil {
		t.Fatalf("rerun: %v", err)
	}
}
