// seed_bench_tenant builds a disposable benchmark database holding a
// deterministic, multi-year synthetic Apple Health history for one tenant.
//
// Safety model: the tool only ever writes to a database whose name matches
// ^health_bench(_[a-z0-9]+)?$ and that carries the bench_fixture_marker table
// it created itself (--create-db). Registry objects, the tenant schema and its
// login live only inside that database. The corpus is rendered as an Apple
// Health export.xml and imported through storage.ImportSession, the same path
// as cmd/import and the Admin UI, so receipts, origin, grain, quality filtering
// and sleep expansion are produced by the real ingest code. All values are
// synthetic.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"health-receiver/internal/applehealth"
	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
)

const (
	isoDate         = "2006-01-02"
	defaultUsername = "bench"
	defaultSchema   = "health_bench"
	defaultAnchor   = "2026-12-01"
	defaultTZ       = "Europe/Belgrade"
	minDays         = 30
	maxDays         = 4000
	markerTable     = "bench_fixture_marker"
	markerCreator   = "seed_bench_tenant"
)

var benchDBName = regexp.MustCompile(`^health_bench(_[a-z0-9]+)?$`)

type config struct {
	dsn      string
	adminDSN string
	createDB bool
	days     int
	anchor   string
	tz       string
	density  string
	seed     uint64
	badFrac  float64
	dryRun   bool
	xmlOut   string
	out      io.Writer

	// failAfterRecords aborts the XML stream after N records (tests only).
	failAfterRecords int
}

func main() {
	cfg := config{out: os.Stdout}
	flag.StringVar(&cfg.dsn, "dsn", "", "bench database DSN; the database name must match ^health_bench(_[a-z0-9]+)?$")
	flag.StringVar(&cfg.adminDSN, "admin-dsn", "", "with --create-db: DSN of an admin database (default: --dsn with database=postgres)")
	flag.BoolVar(&cfg.createDB, "create-db", false, "drop (if it is a marked bench database) and recreate the bench database, then write the marker")
	flag.IntVar(&cfg.days, "days", 3500, fmt.Sprintf("synthetic history length in days [%d, %d]", minDays, maxDays))
	flag.StringVar(&cfg.anchor, "anchor", defaultAnchor, "YYYY-MM-DD last day, or 'today' (not reproducible across days)")
	flag.StringVar(&cfg.tz, "tz", defaultTZ, "tenant-local timezone")
	flag.StringVar(&cfg.density, "density", string(DensityProd), "sample density: review | prod")
	flag.Uint64Var(&cfg.seed, "seed", 1, "deterministic RNG seed")
	flag.Float64Var(&cfg.badFrac, "impossible-fraction", 0, "share of heart_rate/HRV samples replaced by out-of-range values to exercise the quality gate [0,1)")
	flag.BoolVar(&cfg.dryRun, "dry-run", false, "generate and hash only; no database access")
	flag.StringVar(&cfg.xmlOut, "xml-out", "", "with --dry-run: also write the export.xml to this path")
	flag.Parse()
	if err := run(cfg); err != nil {
		log.Fatal(err)
	}
}

func buildGen(cfg config) (GenConfig, error) {
	if cfg.days < minDays || cfg.days > maxDays {
		return GenConfig{}, fmt.Errorf("--days must be in [%d, %d]", minDays, maxDays)
	}
	if cfg.density != string(DensityReview) && cfg.density != string(DensityProd) {
		return GenConfig{}, fmt.Errorf("--density must be %q or %q", DensityReview, DensityProd)
	}
	if cfg.badFrac < 0 || cfg.badFrac >= 1 {
		return GenConfig{}, fmt.Errorf("--impossible-fraction must be in [0, 1)")
	}
	loc, err := time.LoadLocation(cfg.tz)
	if err != nil {
		return GenConfig{}, fmt.Errorf("load timezone %q: %w", cfg.tz, err)
	}
	var anchor time.Time
	if strings.EqualFold(cfg.anchor, "today") {
		now := time.Now().In(loc)
		anchor = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	} else if anchor, err = time.ParseInLocation(isoDate, cfg.anchor, loc); err != nil {
		return GenConfig{}, fmt.Errorf("anchor must be YYYY-MM-DD or today: %w", err)
	}
	return GenConfig{Seed: cfg.seed, Days: cfg.days, Anchor: anchor, Loc: loc, Density: Density(cfg.density), ImpossibleFrac: cfg.badFrac}, nil
}

// dbNameFromDSN extracts and validates the target database name.
func dbNameFromDSN(dsn string) (string, error) {
	if dsn == "" {
		return "", errors.New("--dsn is required for database writes")
	}
	cc, err := pgconn.ParseConfig(dsn)
	if err != nil {
		return "", fmt.Errorf("parse --dsn: %w", err)
	}
	if !benchDBName.MatchString(cc.Database) {
		return "", fmt.Errorf("refusing target database %q: name must match %s", cc.Database, benchDBName)
	}
	return cc.Database, nil
}

func withDatabase(dsn, db string) (string, error) {
	cc, err := pgconn.ParseConfig(dsn)
	if err != nil {
		return "", err
	}
	cc.Database = db
	// Rebuild a keyword DSN; passwords are never printed by this tool.
	parts := []string{"host=" + cc.Host, fmt.Sprintf("port=%d", cc.Port), "user=" + cc.User, "dbname=" + db}
	if cc.Password != "" {
		parts = append(parts, "password="+cc.Password)
	}
	if cc.TLSConfig == nil {
		parts = append(parts, "sslmode=disable")
	}
	return strings.Join(parts, " "), nil
}

func run(cfg config) error {
	out := cfg.out
	if out == nil {
		out = io.Discard
	}
	gen, err := buildGen(cfg)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "bench window: %s..%s (%d days, tz=%s, density=%s, seed=%d, generator v%d)\n",
		gen.From().Format(isoDate), gen.Anchor.Format(isoDate), cfg.days, cfg.tz, cfg.density, cfg.seed, generatorVersion)

	if cfg.dryRun {
		start := time.Now()
		h := NewHasher(gen.Loc)
		for i := 0; i < gen.Days; i++ {
			gen.GenerateDay(i, h.Add)
		}
		fmt.Fprintf(out, "dry-run: records=%d sha256=%s generated_in=%s\n", h.Rows, h.Sum(), time.Since(start).Round(time.Millisecond))
		if cfg.xmlOut != "" {
			f, err := os.Create(cfg.xmlOut)
			if err != nil {
				return err
			}
			defer f.Close()
			return gen.WriteXML(f)
		}
		return nil
	}

	dbName, err := dbNameFromDSN(cfg.dsn)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Hour)
	defer cancel()

	created := false
	if cfg.createDB {
		admin := cfg.adminDSN
		if admin == "" {
			if admin, err = withDatabase(cfg.dsn, "postgres"); err != nil {
				return err
			}
		}
		if err := recreateBenchDB(ctx, admin, cfg.dsn, dbName); err != nil {
			return err
		}
		created = true
	}

	lock, err := lockAndVerifyTarget(ctx, cfg.dsn, dbName)
	if err != nil {
		return err
	}
	defer lock.Close(context.Background())

	if err := loadCorpus(ctx, cfg, gen, out); err != nil {
		if created {
			// We created this database in this run: leave no half-loaded state.
			lock.Close(context.Background())
			if derr := dropBenchDB(context.Background(), cfg, dbName); derr != nil {
				err = fmt.Errorf("%w (cleanup drop failed: %v)", err, derr)
			}
		}
		return err
	}
	return nil
}

func quoteIdent(s string) string { return pgx.Identifier{s}.Sanitize() }

func adminDSNFor(cfg config) (string, error) {
	if cfg.adminDSN != "" {
		return cfg.adminDSN, nil
	}
	return withDatabase(cfg.dsn, "postgres")
}

func dropBenchDB(ctx context.Context, cfg config, name string) error {
	admin, err := adminDSNFor(cfg)
	if err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+quoteIdent(name)+" WITH (FORCE)")
	return err
}

// recreateBenchDB drops the database only when it already is a marked bench
// database, then creates a fresh one and writes the marker.
func recreateBenchDB(ctx context.Context, adminDSN, targetDSN, name string) error {
	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		return fmt.Errorf("connect admin database: %w", err)
	}
	defer admin.Close(ctx)
	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname=$1)`, name).Scan(&exists); err != nil {
		return err
	}
	if exists {
		l, err := lockAndVerifyTarget(ctx, targetDSN, name)
		if err != nil {
			return fmt.Errorf("refusing to drop existing database %q: %w", name, err)
		}
		l.Close(ctx)
		if _, err := admin.Exec(ctx, "DROP DATABASE "+quoteIdent(name)+" WITH (FORCE)"); err != nil {
			return fmt.Errorf("drop bench database: %w", err)
		}
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+quoteIdent(name)); err != nil {
		return fmt.Errorf("create bench database: %w", err)
	}
	conn, err := pgx.Connect(ctx, targetDSN)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `CREATE TABLE public.`+markerTable+` (created_by TEXT NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now());
		INSERT INTO public.`+markerTable+` (created_by) VALUES ('`+markerCreator+`')`)
	return err
}

type targetLock struct{ conn *pgx.Conn }

func (l *targetLock) Close(ctx context.Context) {
	if l != nil && l.conn != nil {
		l.conn.Close(ctx)
		l.conn = nil
	}
}

// lockAndVerifyTarget takes a session advisory lock on the database and proves
// it is an exclusively bench-owned database before anything is written: the
// marker exists with the right creator and no foreign schema is present.
func lockAndVerifyTarget(ctx context.Context, dsn, name string) (*targetLock, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect bench database: %w", err)
	}
	h := fnv.New64a()
	h.Write([]byte("seed_bench_tenant:" + name))
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, int64(h.Sum64())).Scan(&got); err != nil || !got {
		conn.Close(ctx)
		if err == nil {
			err = errors.New("another seed_bench_tenant run holds the lock")
		}
		return nil, err
	}
	fail := func(format string, args ...any) (*targetLock, error) {
		conn.Close(ctx)
		return nil, fmt.Errorf(format, args...)
	}
	var cur string
	if err := conn.QueryRow(ctx, `SELECT current_database()`).Scan(&cur); err != nil || cur != name {
		return fail("connected database %q does not match %q", cur, name)
	}
	var marker *string
	if err := conn.QueryRow(ctx, `SELECT to_regclass('public.`+markerTable+`')::text`).Scan(&marker); err != nil || marker == nil {
		return fail("database %q has no %s marker: not a bench fixture", name, markerTable)
	}
	var creator string
	if err := conn.QueryRow(ctx, `SELECT created_by FROM public.`+markerTable+` LIMIT 1`).Scan(&creator); err != nil || creator != markerCreator {
		return fail("database %q marker is not owned by %s", name, markerCreator)
	}
	rows, err := conn.Query(ctx, `SELECT nspname FROM pg_namespace WHERE nspname NOT LIKE 'pg\_%' AND nspname NOT IN ('information_schema','public','health_registry',$1)`, defaultSchema)
	if err != nil {
		return fail("list schemas: %v", err)
	}
	var foreign []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return fail("scan schema: %v", err)
		}
		foreign = append(foreign, n)
	}
	rows.Close()
	if len(foreign) > 0 {
		return fail("database %q contains foreign schemas %v", name, foreign)
	}
	return &targetLock{conn: conn}, nil
}

// loadCorpus provisions the tenant inside the verified database and imports
// the generated export through the real ImportSession.
func loadCorpus(ctx context.Context, cfg config, gen GenConfig, out io.Writer) error {
	provStart := time.Now()
	if err := provisionTenant(ctx, cfg.dsn, out); err != nil {
		return err
	}
	fmt.Fprintf(out, "tenant provisioned (registry, schema contract, indexes): elapsed=%s\n", time.Since(provStart).Round(time.Millisecond))

	db, err := storage.NewWithSchema(ctx, cfg.dsn, defaultSchema)
	if err != nil {
		return fmt.Errorf("open tenant db: %w", err)
	}
	defer db.Close()
	var existing int64
	cc, err := pgx.Connect(ctx, cfg.dsn)
	if err != nil {
		return err
	}
	err = cc.QueryRow(ctx, `SELECT count(*) FROM `+quoteIdent(defaultSchema)+`.metric_points`).Scan(&existing)
	cc.Close(ctx)
	if err != nil {
		return fmt.Errorf("count existing points: %w", err)
	}
	if existing > 0 {
		return fmt.Errorf("tenant already holds %d points; use --create-db to recreate the bench database", existing)
	}

	start := time.Now()
	session, err := db.BeginAppleHealthXMLImport(storage.ImportOptions{
		SourceName:         "apple-health-bench-import",
		SnapshotAt:         gen.SnapshotAt(),
		UnverifiedCoverage: true,
		CatalogNormalized:  true,
	})
	if err != nil {
		return fmt.Errorf("begin import: %w", err)
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(streamXML(gen, pw, cfg.failAfterRecords)) }()
	var parsed int64
	parseErr := applehealth.ParseXMLWithOptions(pr, applehealth.EmitOptions{Points: func(pts []storage.MetricPoint) {
		parsed += int64(len(pts))
		if err := session.AddPoints(pts); err != nil {
			pr.CloseWithError(err)
		}
	}})
	pr.Close()
	if parseErr != nil {
		session.Abort(parseErr)
		return fmt.Errorf("import stream: %w", parseErr)
	}
	stageDone := time.Since(start)
	counters, err := session.Commit()
	if err != nil {
		return fmt.Errorf("commit import: %w", err)
	}
	fmt.Fprintf(out, "import committed: parsed_points=%d inserted=%d updated=%d skipped=%d stage=%s total=%s rate=%.0f points/s\n",
		counters.ParsedPoints, counters.InsertedPoints, counters.UpdatedPoints, counters.SkippedPoints,
		stageDone.Round(time.Millisecond), time.Since(start).Round(time.Millisecond), float64(counters.InsertedPoints)/time.Since(start).Seconds())
	return nil
}

var errInjected = errors.New("injected stream failure")

// streamXML writes the export; failAfter>0 injects a failure after that many records.
func streamXML(gen GenConfig, w io.Writer, failAfter int) error {
	if failAfter <= 0 {
		return gen.WriteXML(w)
	}
	return gen.WriteXML(&failWriter{w: w, limit: failAfter * 200})
}

type failWriter struct {
	w            io.Writer
	limit, wrote int
}

func (f *failWriter) Write(p []byte) (int, error) {
	if f.wrote+len(p) > f.limit {
		return 0, errInjected
	}
	f.wrote += len(p)
	return f.w.Write(p)
}

// provisionTenant creates the registry objects, a login and the tenant schema
// through the same code paths as tenant provisioning. Secrets are random and
// never printed.
func provisionTenant(ctx context.Context, dsn string, out io.Writer) error {
	reg, err := registry.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open registry: %w", err)
	}
	defer reg.Close()
	if err := reg.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure registry schema: %w", err)
	}
	if _, err := reg.GetByUsername(ctx, defaultUsername); errors.Is(err, registry.ErrUserNotFound) {
		pw := make([]byte, 24)
		if _, err := rand.Read(pw); err != nil {
			return err
		}
		if _, err := reg.CreateLegacyUser(ctx, registry.CreateUserReq{Username: defaultUsername, SchemaName: defaultSchema, Password: hex.EncodeToString(pw)}); err != nil {
			return fmt.Errorf("create bench user: %w", err)
		}
		fmt.Fprintf(out, "created bench user %s (schema %s); credentials are not printed\n", defaultUsername, defaultSchema)
	} else if err != nil {
		return fmt.Errorf("lookup bench user: %w", err)
	}

	boot, err := storage.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open bootstrap db: %w", err)
	}
	defer boot.Close()
	if err := boot.CreateSchema(ctx, defaultSchema); err != nil {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42P06" {
			return fmt.Errorf("create schema: %w", err)
		}
	}
	db, err := storage.NewWithSchema(ctx, dsn, defaultSchema)
	if err != nil {
		return fmt.Errorf("open tenant db: %w", err)
	}
	defer db.Close()
	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		return fmt.Errorf("migrate schema contract: %w", err)
	}
	if err := db.SeedEmptyMetricCatalog(ctx); err != nil {
		return fmt.Errorf("seed metric catalog: %w", err)
	}
	return nil
}
