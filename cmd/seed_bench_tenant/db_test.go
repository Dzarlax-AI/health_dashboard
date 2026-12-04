package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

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

func dsnFor(t testing.TB, admin, db string) string {
	if t != nil {
		t.Helper()
	}
	u, err := url.Parse(admin)
	if err != nil {
		panic(err)
	}
	u.Path = "/" + db
	return u.String()
}

// reserve creates an empty, unmarked database with an EXCLUSIVE CREATE
// DATABASE and only then registers its teardown, so a name collision can never
// make a test delete a database it did not create.
// Test assumption: these tests run against a dedicated disposable cluster where
// no other client creates or drops health_bench* databases (the oid lookup and
// the check-then-drop are not atomic across processes).
func reserve(t *testing.T, admin, name string) {
	t.Helper()
	if err := createExclusive(admin, name); err != nil {
		t.Fatalf("could not exclusively create %s (left untouched): %v", name, err)
	}
	ctx := context.Background()
	a, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	var oid uint32
	err = a.QueryRow(ctx, `SELECT oid FROM pg_database WHERE datname=$1`, name).Scan(&oid)
	a.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Teardown drops only the instance created here, never a same-named replacement.
	t.Cleanup(func() { dropIfOID(admin, name, oid) })
}

func createExclusive(admin, name string) error {
	ctx := context.Background()
	a, err := pgx.Connect(ctx, admin)
	if err != nil {
		return err
	}
	defer a.Close(ctx)
	_, err = a.Exec(ctx, "CREATE DATABASE "+quoteIdent(name))
	return err
}

// ownedDB tracks a database the CLI is about to create. Teardown only drops the
// exact instance (oid) the test observed after a successful run, never a
// database that merely has the same name.
type ownedDB struct {
	admin, name string
	oid         uint32
	bound       bool
}

func ownCLIDatabase(t *testing.T, admin, name string) *ownedDB {
	t.Helper()
	if exists(t, admin, name) {
		t.Fatalf("database %s already exists; refusing to adopt it", name)
	}
	o := &ownedDB{admin: admin, name: name}
	t.Cleanup(func() {
		if o.bound {
			dropIfOID(admin, name, o.oid)
		}
	})
	return o
}

// Bind records the oid of the database the CLI just created (marker required).
func (o *ownedDB) Bind(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, dsnFor(t, o.admin, o.name))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	var m *string
	var oid uint32
	if err := c.QueryRow(ctx, `SELECT to_regclass('public.`+markerTable+`')::text, (SELECT oid FROM pg_database WHERE datname=current_database())`).Scan(&m, &oid); err != nil || m == nil {
		t.Fatalf("database %s is not a marked bench fixture (err=%v)", o.name, err)
	}
	o.oid, o.bound = oid, true
}

// dropIfOID force-drops name only if it still has the given oid. Same
// dedicated-cluster assumption as reserve: lookup and drop are not atomic.
func dropIfOID(admin, name string, oid uint32) bool {
	ctx := context.Background()
	c, err := pgx.Connect(ctx, admin)
	if err != nil {
		return false
	}
	defer c.Close(ctx)
	var cur uint32
	if err := c.QueryRow(ctx, `SELECT oid FROM pg_database WHERE datname=$1`, name).Scan(&cur); err != nil || cur != oid {
		return false
	}
	_, err = c.Exec(ctx, "DROP DATABASE IF EXISTS "+quoteIdent(name)+" WITH (FORCE)")
	return err == nil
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
	own := ownCLIDatabase(t, admin, name)
	var out bytes.Buffer
	cfg := smallCfg(admin, name, &out)
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v\n%s", err, out.String())
	}
	own.Bind(t)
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
	var scored, versioned int
	if err := conn.QueryRow(ctx, `SELECT count(*) FILTER (WHERE readiness BETWEEN 0 AND 100), count(*) FILTER (WHERE score_version = $1)
		FROM `+defaultSchema+`.daily_scores WHERE date >= '2026-10-08'`, storage.ScoreVersion).Scan(&scored, &versioned); err != nil {
		t.Fatal(err)
	}
	if scored < 10 || versioned < 10 {
		t.Fatalf("readiness/score_version missing after BackfillScores: scored=%d versioned=%d", scored, versioned)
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
	reserve(t, admin, name)
	ctx := context.Background()
	c, err := pgx.Connect(ctx, dsnFor(t, admin, name))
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

// A test must never adopt (and later delete) a database it did not create.
func TestReserveRefusesExistingName(t *testing.T) {
	admin := adminDSN(t)
	name := newBenchName(t)
	reserve(t, admin, name)
	ctx := context.Background()
	c, _ := pgx.Connect(ctx, dsnFor(t, admin, name))
	defer c.Close(ctx)
	c.Exec(ctx, `CREATE TABLE public.sentinel(v int); INSERT INTO public.sentinel VALUES (7)`)
	if err := createExclusive(admin, name); err == nil {
		t.Fatal("exclusive create accepted an existing database name")
	}
	var v int
	if err := c.QueryRow(ctx, `SELECT v FROM public.sentinel`).Scan(&v); err != nil || v != 7 {
		t.Fatalf("pre-existing database damaged: %v %v", v, err)
	}
}

func TestRefusesForeignSchemaAndNonBenchName(t *testing.T) {
	admin := adminDSN(t)
	name := newBenchName(t)
	own := ownCLIDatabase(t, admin, name)
	var out bytes.Buffer
	if err := run(smallCfg(admin, name, &out)); err != nil {
		t.Fatal(err)
	}
	own.Bind(t)
	ctx := context.Background()
	c, _ := pgx.Connect(ctx, dsnFor(t, admin, name))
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
	c.Exec(ctx, `DROP SCHEMA health_production_copy CASCADE`)

	// A provisioned (even if emptied) fixture is refused without --create-db,
	// before any registry/schema DDL runs, and its state is untouched.
	var before, after string
	q := `SELECT (SELECT count(*) FROM health_registry.users)||'/'||(SELECT count(*) FROM health_bench.metric_points)||'/'||(SELECT count(*) FROM health_bench.import_runs)`
	c.QueryRow(ctx, q).Scan(&before)
	c.Exec(ctx, `TRUNCATE health_bench.metric_points CASCADE`) // zero points but stale derived state remains
	c.QueryRow(ctx, q).Scan(&before)
	cfg := smallCfg(admin, name, &out)
	cfg.createDB = false
	if err := run(cfg); err == nil || !strings.Contains(err.Error(), "already provisioned") {
		t.Fatalf("want already-provisioned refusal, got %v", err)
	}
	c.QueryRow(ctx, q).Scan(&after)
	if before != after {
		t.Fatalf("refused run changed state: %s -> %s", before, after)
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
	own := ownCLIDatabase(t, admin, name)
	var out bytes.Buffer
	cfg := smallCfg(admin, name, &out)
	cfg.failAfterRecords = 5000
	if err := run(cfg); err == nil {
		t.Fatal("expected injected failure")
	}
	if exists(t, admin, name) {
		t.Fatal("failed load left a half-loaded bench database behind")
	}
	cfg.failAfterRecords = 0
	if err := run(cfg); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	own.Bind(t)
}

// A staging failure in the FINAL batch (flushed by the parser after EOF, where
// closing the pipe cannot signal it) must still fail the run and publish nothing.
func TestFinalBatchStagingFailureFailsRun(t *testing.T) {
	admin := adminDSN(t)
	g := testGen(t, 30, "2026-11-01", DensityProd, 4)
	batches := 0
	parsePointsBatches(t, g, func() { batches++ })
	if batches < 2 {
		t.Fatalf("batches=%d", batches)
	}
	name := newBenchName(t)
	ownCLIDatabase(t, admin, name)
	var out bytes.Buffer
	cfg := smallCfg(admin, name, &out)
	cfg.stageHook = func(b int) error {
		if b == batches {
			return fmt.Errorf("injected failure in final batch %d", b)
		}
		return nil
	}
	err := run(cfg)
	if err == nil || !strings.Contains(err.Error(), "final batch") {
		t.Fatalf("want final-batch failure, got %v", err)
	}
	if strings.Contains(out.String(), "import committed") {
		t.Fatalf("run reported a commit after a failed batch:\n%s", out.String())
	}
	if exists(t, admin, name) {
		t.Fatal("database survived the failed run")
	}
}

// Two overlapping runs for one target: one wins, the other is refused by the
// lifecycle lock and must not disturb the winner's database.
func TestConcurrentRunsAreSerialized(t *testing.T) {
	admin := adminDSN(t)
	name := newBenchName(t)
	own := ownCLIDatabase(t, admin, name)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out bytes.Buffer
			errs[i] = run(smallCfg(admin, name, &out))
		}()
	}
	wg.Wait()
	var ok, locked int
	for _, e := range errs {
		switch {
		case e == nil:
			ok++
		case strings.Contains(e.Error(), "holds the lock"):
			locked++
		default:
			t.Fatalf("unexpected error: %v", e)
		}
	}
	if ok != 1 || locked != 1 {
		t.Fatalf("ok=%d locked=%d errs=%v", ok, locked, errs)
	}
	own.Bind(t)
	ctx := context.Background()
	c, err := pgx.Connect(ctx, dsnFor(t, admin, name))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	var n int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM health_bench.metric_points`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("winner's data missing: n=%d err=%v", n, err)
	}
}

// startCluster launches a second throwaway PostgreSQL server reachable only
// through a Unix socket inside a private (0700) temp directory: no TCP listener.
func startCluster(t *testing.T) string {
	t.Helper()
	initdb, err := exec.LookPath("initdb")
	if err != nil {
		t.Skip("initdb not on PATH")
	}
	pgctl, _ := exec.LookPath("pg_ctl")
	dir, err := os.MkdirTemp("", "pgb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) }) // registered first: runs last, even if startup is skipped
	env := append(os.Environ(), "LC_ALL=en_US.UTF-8")
	cmd := exec.Command(initdb, "-D", filepath.Join(dir, "pg"), "-U", "postgres", "--auth=trust")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("initdb failed: %v %s", err, out)
	}
	port := 56000 + rand.IntN(2000)
	cmd = exec.Command(pgctl, "-D", filepath.Join(dir, "pg"), "-o", "-p "+strconv.Itoa(port)+" -k "+dir+" -c listen_addresses=", "-l", filepath.Join(dir, "log"), "-w", "start")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("pg_ctl start failed: %v %s", err, out)
	}
	t.Cleanup(func() {
		c := exec.Command(pgctl, "-D", filepath.Join(dir, "pg"), "-m", "fast", "stop")
		c.Env = env
		c.Run()
	})
	return "postgres://postgres@/postgres?host=" + url.QueryEscape(dir) + "&port=" + strconv.Itoa(port) + "&sslmode=disable"
}

// --dsn on one cluster with a valid marker must never authorize dropping a
// same-named unmarked database on the cluster named by --admin-dsn.
func TestRefusesDifferentClusters(t *testing.T) {
	adminA := adminDSN(t)
	adminB := startCluster(t)
	name := newBenchName(t)
	var out bytes.Buffer
	own := ownCLIDatabase(t, adminA, name)
	if err := run(smallCfg(adminA, name, &out)); err != nil { // marked fixture on cluster A
		t.Fatal(err)
	}
	own.Bind(t)
	reserve(t, adminB, name) // unmarked same-named database on cluster B
	ctx := context.Background()
	cb, err := pgx.Connect(ctx, dsnFor(t, adminB, name))
	if err != nil {
		t.Fatal(err)
	}
	defer cb.Close(ctx)
	cb.Exec(ctx, `CREATE TABLE public.sentinel(v int); INSERT INTO public.sentinel VALUES (99)`)

	// Same host/port mismatch is refused up front.
	cfg := smallCfg(adminA, name, &out)
	cfg.adminDSN = adminB
	if err := run(cfg); err == nil || !strings.Contains(err.Error(), "same server") {
		t.Fatalf("want same-server refusal, got %v", err)
	}
	// Even with equal host:port aliases (127.0.0.1 vs localhost style) the
	// server identity check must catch a different cluster: simulate by
	// bypassing the host check and calling the verifier directly.
	cl, _ := newCluster(dsnFor(t, adminA, name), "")
	cl.admin, _ = pgx.ParseConfig(dsnFor(t, adminB, "postgres"))
	ac, err := pgx.ConnectConfig(ctx, cl.admin)
	if err != nil {
		t.Fatal(err)
	}
	defer ac.Close(ctx)
	if _, err := verifyTarget(ctx, cl, ac, false); err == nil || !strings.Contains(err.Error(), "different PostgreSQL clusters") {
		t.Fatalf("want cluster-identity refusal, got %v", err)
	}
	var v int
	if err := cb.QueryRow(ctx, `SELECT v FROM public.sentinel`).Scan(&v); err != nil || v != 99 {
		t.Fatalf("sentinel on the other cluster damaged: %v %v", v, err)
	}
}

func TestAdminConfigPreservesCredentialsAndTLS(t *testing.T) {
	cl, err := newCluster("host=db.example port=6432 user='a b' password='p\\'q r' dbname=health_bench sslmode=require", "")
	if err != nil {
		t.Fatal(err)
	}
	if cl.admin.Database != "postgres" || cl.target.Database != "health_bench" {
		t.Fatalf("databases: admin=%q target=%q", cl.admin.Database, cl.target.Database)
	}
	if cl.admin.User != "a b" || cl.admin.Password != "p'q r" || cl.admin.Host != "db.example" || cl.admin.Port != 6432 {
		t.Fatalf("credentials/routing lost: %+v", cl.admin.Config.Host)
	}
	if cl.admin.TLSConfig == nil {
		t.Fatal("TLS settings lost in the maintenance config")
	}
	if _, err := newCluster("host=a port=1 user=u dbname=health_bench", "host=b port=1 user=u dbname=postgres"); err == nil {
		t.Fatal("admin-dsn on another host accepted")
	}
}

func TestClusterConfigRejectsUnsafeRoutes(t *testing.T) {
	for name, tc := range map[string]struct{ dsn, admin string }{
		"multi-host":            {"postgres://u@a:1,b:1/health_bench", ""},
		"target_session_attrs":  {"postgres://u@a:1/health_bench?target_session_attrs=primary", ""},
		"keyword attrs":         {"host=a port=1 user=u dbname=health_bench target_session_attrs=read-write", ""},
		"admin in other db":     {"postgres://u@a:1/health_bench", "postgres://u@a:1/template1"},
		"admin multi-host":      {"postgres://u@a:1/health_bench", "postgres://u@a:1,b:1/postgres"},
		"admin on other server": {"postgres://u@a:1/health_bench", "postgres://u@b:1/postgres"},
	} {
		if _, err := newCluster(tc.dsn, tc.admin); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := newCluster("postgres://u@a:1/health_bench", "postgres://u@a:1/postgres"); err != nil {
		t.Errorf("canonical admin dsn rejected: %v", err)
	}
	// A password that merely contains the option name is not a routing setting.
	if _, err := newCluster("host=a port=1 user=u password='target_session_attrs=primary' dbname=health_bench", ""); err != nil {
		t.Errorf("password containing the option name rejected: %v", err)
	}
	// Environment-provided routing counts too.
	t.Setenv("PGTARGETSESSIONATTRS", "read-write")
	if _, err := newCluster("postgres://u@a:1/health_bench", ""); err == nil {
		t.Error("PGTARGETSESSIONATTRS accepted")
	}
}

func TestClusterConfigRejectsServiceFileRoutes(t *testing.T) {
	dir := t.TempDir()
	svc := filepath.Join(dir, "pg_service.conf")
	conf := "[multi]\nhost=a.example,b.example\nport=5432,5432\ndbname=health_bench\nuser=u\n" +
		"[attrs]\nhost=a.example\nport=5432\ndbname=health_bench\nuser=u\ntarget_session_attrs=read-write\n" +
		"[ok]\nhost=a.example\nport=5432\ndbname=health_bench\nuser=u\n"
	if err := os.WriteFile(svc, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGSERVICEFILE", svc)
	for _, name := range []string{"multi", "attrs"} {
		if _, err := newCluster("service="+name, ""); err == nil {
			t.Errorf("service profile %q with unsafe routing accepted", name)
		}
	}
	if _, err := newCluster("service=ok", ""); err != nil {
		t.Errorf("safe service profile rejected: %v", err)
	}
}

// Every physical connection is checked against the verified identity: a route
// change (different oid) or a missing marker fails closed.
func TestGuardRejectsMismatchedIdentity(t *testing.T) {
	admin := adminDSN(t)
	name := newBenchName(t)
	own := ownCLIDatabase(t, admin, name)
	var out bytes.Buffer
	if err := run(smallCfg(admin, name, &out)); err != nil {
		t.Fatal(err)
	}
	own.Bind(t)
	ctx := context.Background()
	target := dsnFor(t, admin, name)
	c, err := pgx.Connect(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	sid, err := sysID(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	good := identity{sysID: sid, oid: own.oid, name: name}
	if err := checkIdentity(ctx, c, good); err != nil {
		t.Fatalf("matching identity rejected: %v", err)
	}
	for label, bad := range map[string]identity{
		"oid":   {sysID: sid, oid: own.oid + 1, name: name},
		"sysid": {sysID: sid + 1, oid: own.oid, name: name},
		"name":  {sysID: sid, oid: own.oid, name: "health_bench_other"},
	} {
		if err := checkIdentity(ctx, c, bad); err == nil {
			t.Errorf("mismatched %s accepted", label)
		}
	}
	// The pool-level guard refuses to hand out a connection on mismatch.
	if _, err := guardedPool(ctx, target, identity{sysID: sid, oid: own.oid + 1, name: name}, "", 1); err == nil {
		t.Error("guarded pool opened with a mismatched oid")
	}
	p, err := guardedPool(ctx, target, good, defaultSchema, 1)
	if err != nil {
		t.Fatalf("guarded pool with the right identity: %v", err)
	}
	p.Close()
}

// The marker is written only into the database instance this run created.
func TestMarkerRequiresCreatedOID(t *testing.T) {
	admin := adminDSN(t)
	name := newBenchName(t)
	reserve(t, admin, name)
	ctx := context.Background()
	cl, err := newCluster(dsnFor(t, admin, name), "")
	if err != nil {
		t.Fatal(err)
	}
	ac, err := pgx.ConnectConfig(ctx, cl.admin)
	if err != nil {
		t.Fatal(err)
	}
	defer ac.Close(ctx)
	oid, found, err := dbOID(ctx, ac, name)
	if err != nil || !found {
		t.Fatal("reserved database not found")
	}
	if err := writeMarker(ctx, cl, ac, oid+1); err == nil {
		t.Fatal("marker written for a mismatched oid")
	}
	c, _ := pgx.Connect(ctx, dsnFor(t, admin, name))
	defer c.Close(ctx)
	var m *string
	c.QueryRow(ctx, `SELECT to_regclass('public.`+markerTable+`')::text`).Scan(&m)
	if m != nil {
		t.Fatal("target was marked despite the oid mismatch")
	}
	if err := writeMarker(ctx, cl, ac, oid); err != nil {
		t.Fatalf("marker with the right oid: %v", err)
	}
}

// Test teardown must not delete a replacement database with the same name.
// replaceDB drops name and creates a same-named replacement, returning the
// replacement's oid captured immediately after its successful creation.
func replaceDB(t *testing.T, admin, name string) uint32 {
	t.Helper()
	ctx := context.Background()
	a, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	if _, err := a.Exec(ctx, "DROP DATABASE "+quoteIdent(name)+" WITH (FORCE)"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Exec(ctx, "CREATE DATABASE "+quoteIdent(name)); err != nil {
		t.Fatal(err)
	}
	var oid uint32
	if err := a.QueryRow(ctx, `SELECT oid FROM pg_database WHERE datname=$1`, name).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	return oid
}

func TestDropIfOIDSkipsReplacement(t *testing.T) {
	admin := adminDSN(t)
	name := newBenchName(t)
	reserve(t, admin, name)
	ctx := context.Background()
	a, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	var orig uint32
	if err := a.QueryRow(ctx, `SELECT oid FROM pg_database WHERE datname=$1`, name).Scan(&orig); err != nil {
		t.Fatal(err)
	}
	repl := replaceDB(t, admin, name)
	// The replacement belongs to this test: its teardown uses the captured oid only.
	t.Cleanup(func() { dropIfOID(admin, name, repl) })
	if dropIfOID(admin, name, orig) {
		t.Fatal("teardown dropped a replacement database with a different oid")
	}
	if !exists(t, admin, name) {
		t.Fatal("replacement database is gone")
	}
}

// After every cleanup of the sub-test has run, the replacement must still exist.
func TestReserveTeardownSkipsReplacement(t *testing.T) {
	admin := adminDSN(t)
	name := newBenchName(t)
	var repl uint32
	ok := t.Run("create", func(t *testing.T) {
		reserve(t, admin, name)
		repl = replaceDB(t, admin, name)
	}) // reserve's teardown (original oid) runs here
	if !ok || repl == 0 {
		t.Fatal("sub-test failed; replacement never created")
	}
	t.Cleanup(func() { dropIfOID(admin, name, repl) })
	if !exists(t, admin, name) {
		t.Fatal("reserve teardown deleted a same-named replacement")
	}
}

// Positive routing case: an explicit default target_session_attrs=any is fine.
func TestClusterConfigAllowsSessionAttrsAny(t *testing.T) {
	if _, err := newCluster("host=a port=1 user=u dbname=health_bench target_session_attrs=any", ""); err != nil {
		t.Fatalf("target_session_attrs=any rejected: %v", err)
	}
}
