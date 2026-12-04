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
	"github.com/jackc/pgx/v5/pgxpool"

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
	// stageHook runs before each staged batch (1-based); an error fails that
	// batch (tests only).
	stageHook func(batch int) error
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

// cluster pins the target and the maintenance connection to ONE server: the
// maintenance config is a copy of the parsed target config (all TLS, routing and
// credentials preserved) with only the database changed. An explicit
// --admin-dsn must name the same host and port; the server identity is proven
// again with pg_control_system() before anything destructive happens.
type cluster struct {
	name   string
	target *pgx.ConnConfig
	admin  *pgx.ConnConfig
}

func newCluster(dsn, adminDSN string) (*cluster, error) {
	name, err := dbNameFromDSN(dsn)
	if err != nil {
		return nil, err
	}
	target, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse --dsn: %w", err)
	}
	// Exactly one route: multi-host lists and a non-default target_session_attrs
	// (the default, "any", is allowed) can send later connections to a different server.
	if unsafeRoute(target) {
		return nil, errors.New("--dsn must name a single host and must not set target_session_attrs other than any")
	}
	admin := target.Copy()
	admin.Database = "postgres"
	if adminDSN != "" {
		if admin, err = pgx.ParseConfig(adminDSN); err != nil {
			return nil, fmt.Errorf("parse --admin-dsn: %w", err)
		}
		if admin.Database != "postgres" {
			return nil, fmt.Errorf("--admin-dsn must name the canonical maintenance database \"postgres\", not %q (the lifecycle lock lives there)", admin.Database)
		}
		if unsafeRoute(admin) {
			return nil, errors.New("--admin-dsn must name a single host and must not set target_session_attrs other than any")
		}
		if admin.Host != target.Host || admin.Port != target.Port {
			return nil, fmt.Errorf("--admin-dsn (%s:%d) and --dsn (%s:%d) must name the same server", admin.Host, admin.Port, target.Host, target.Port)
		}
	}
	return &cluster{name: name, target: target, admin: admin}, nil
}

func sysID(ctx context.Context, c *pgx.Conn) (int64, error) {
	var id int64
	err := c.QueryRow(ctx, `SELECT system_identifier FROM pg_control_system()`).Scan(&id)
	return id, err
}

// multiRoute reports a DSN naming more than one host/port (sslmode=prefer's
// plain-text fallback keeps the same host and is fine).
func multiRoute(c *pgx.ConnConfig) bool {
	for _, f := range c.Fallbacks {
		if f.Host != c.Host || f.Port != c.Port {
			return true
		}
	}
	return false
}

// unsafeRoute inspects the PARSED config (so service files, PGSERVICE and the
// PG* environment count, and passwords containing option names do not):
// several hosts, or a target_session_attrs other than the default (pgconn
// installs a ValidateConnect hook only then).
func unsafeRoute(c *pgx.ConnConfig) bool {
	return multiRoute(c) || c.ValidateConnect != nil
}

// identity is the verified fixture: server, database oid and name.
type identity struct {
	sysID int64
	oid   uint32
	name  string
}

// checkIdentity fails closed unless the connection reaches exactly the verified
// fixture: same server, same database oid and name, bench marker present.
func checkIdentity(ctx context.Context, c *pgx.Conn, id identity) error {
	var sid int64
	var oid uint32
	var cur string
	var marker *string
	if err := c.QueryRow(ctx, `SELECT (SELECT system_identifier FROM pg_control_system()), current_database(),
		(SELECT oid FROM pg_database WHERE datname=current_database()), to_regclass('public.`+markerTable+`')::text`).Scan(&sid, &cur, &oid, &marker); err != nil {
		return fmt.Errorf("identity check: %w", err)
	}
	if sid != id.sysID || oid != id.oid || cur != id.name || marker == nil {
		return fmt.Errorf("connection does not reach the verified bench database %q (server/oid/marker mismatch)", id.name)
	}
	return nil
}

// guardedPool opens a write-capable pool whose every physical connection is
// identity-checked before use (and gets the tenant search_path if schema != "").
func guardedPool(ctx context.Context, dsn string, id identity, schema string, maxConns int32) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse pg config: %w", err)
	}
	if unsafeRoute(config.ConnConfig) {
		return nil, errors.New("multi-host DSNs and target_session_attrs other than any are not allowed")
	}
	config.MaxConns = maxConns
	config.MinConns = 0
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if err := checkIdentity(ctx, conn, id); err != nil {
			return err
		}
		if schema != "" {
			_, err := conn.Exec(ctx, "SET search_path = "+quoteIdent(schema))
			return err
		}
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

func dbOID(ctx context.Context, c *pgx.Conn, name string) (oid uint32, found bool, err error) {
	err = c.QueryRow(ctx, `SELECT oid FROM pg_database WHERE datname=$1`, name).Scan(&oid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return oid, err == nil, err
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

	cl, err := newCluster(cfg.dsn, cfg.adminDSN)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Hour)
	defer cancel()

	admin, err := pgx.ConnectConfig(ctx, cl.admin)
	if err != nil {
		return fmt.Errorf("connect maintenance database: %w", err)
	}
	defer admin.Close(context.Background())
	// One lifecycle lock on the maintenance database covers verification,
	// recreation, load and cleanup (advisory locks are per database, and the
	// maintenance database is common to every run against this cluster).
	h := fnv.New64a()
	h.Write([]byte("seed_bench_tenant:" + cl.name))
	var got bool
	if err := admin.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, int64(h.Sum64())).Scan(&got); err != nil {
		return err
	}
	if !got {
		return fmt.Errorf("another seed_bench_tenant run holds the lock for %q", cl.name)
	}

	var createdOID uint32
	created := false
	if cfg.createDB {
		oid, found, err := dbOID(ctx, admin, cl.name)
		if err != nil {
			return err
		}
		if found {
			if _, err := verifyTarget(ctx, cl, admin, false); err != nil {
				return fmt.Errorf("refusing to drop existing database %q: %w", cl.name, err)
			}
			// Verification just proved this very database (same server, same oid).
			if now, _, err := dbOID(ctx, admin, cl.name); err != nil || now != oid {
				return fmt.Errorf("database %q changed during verification", cl.name)
			}
			if _, err := admin.Exec(ctx, "DROP DATABASE "+quoteIdent(cl.name)+" WITH (FORCE)"); err != nil {
				return fmt.Errorf("drop bench database: %w", err)
			}
		}
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+quoteIdent(cl.name)); err != nil {
			return fmt.Errorf("create bench database: %w", err)
		}
		created = true
		var okOID bool
		if createdOID, okOID, err = dbOID(ctx, admin, cl.name); err != nil || !okOID {
			if err == nil {
				err = errors.New("created database not found")
			}
			return err
		}
		if err := writeMarker(ctx, cl, admin, createdOID); err != nil {
			dropCreated(cl, admin, createdOID)
			return err
		}
	}
	id, err := verifyTarget(ctx, cl, admin, true)
	if err != nil {
		if created {
			dropCreated(cl, admin, createdOID)
		}
		return err
	}

	if err := loadCorpus(ctx, cfg, gen, out, id); err != nil {
		if created {
			// We created this database in this run: leave no half-loaded state.
			if derr := dropCreated(cl, admin, createdOID); derr != nil {
				err = fmt.Errorf("%w (cleanup: %v)", err, derr)
			}
		}
		return err
	}
	return nil
}

// dropCreated drops the database this run created, but only if it is still the
// same instance (oid) and the lock-holding maintenance connection is alive.
func dropCreated(cl *cluster, admin *pgx.Conn, oid uint32) error {
	ctx := context.Background()
	now, found, err := dbOID(ctx, admin, cl.name)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if now != oid {
		return fmt.Errorf("database %q is no longer the instance this run created; not dropping it", cl.name)
	}
	_, err = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+quoteIdent(cl.name)+" WITH (FORCE)")
	return err
}

// writeMarker connects to the target through the pinned config, proves it is
// the database just created (same server and oid) and writes the marker.
func writeMarker(ctx context.Context, cl *cluster, admin *pgx.Conn, oid uint32) error {
	conn, err := pgx.ConnectConfig(ctx, cl.target)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	id, err := sameDatabase(ctx, cl, admin, conn)
	if err != nil {
		return err
	}
	if id.oid != oid {
		return fmt.Errorf("target database oid %d is not the database this run created (%d); marker not written", id.oid, oid)
	}
	if _, err := conn.Exec(ctx, `CREATE TABLE public.`+markerTable+` (created_by TEXT NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now());
		INSERT INTO public.`+markerTable+` (created_by) VALUES ('`+markerCreator+`')`); err != nil {
		return err
	}
	return nil
}

// sameDatabase proves the target connection and the maintenance connection
// talk to the same server and that the target's current database is the one the
// maintenance connection sees under that name.
func sameDatabase(ctx context.Context, cl *cluster, admin, target *pgx.Conn) (identity, error) {
	a, err := sysID(ctx, admin)
	if err != nil {
		return identity{}, fmt.Errorf("read maintenance server identity: %w", err)
	}
	b, err := sysID(ctx, target)
	if err != nil {
		return identity{}, fmt.Errorf("read target server identity: %w", err)
	}
	if a != b {
		return identity{}, errors.New("--dsn and the maintenance connection reach different PostgreSQL clusters")
	}
	var cur string
	var tOID uint32
	if err := target.QueryRow(ctx, `SELECT current_database(), (SELECT oid FROM pg_database WHERE datname=current_database())`).Scan(&cur, &tOID); err != nil {
		return identity{}, err
	}
	aOID, found, err := dbOID(ctx, admin, cl.name)
	if err != nil || !found || cur != cl.name || aOID != tOID {
		return identity{}, fmt.Errorf("target connection is not database %q of the maintenance server", cl.name)
	}
	return identity{sysID: a, oid: tOID, name: cl.name}, nil
}

// verifyTarget proves, before anything is written, that the database is an
// exclusively bench-owned fixture on the pinned cluster: marker with the right
// creator, no schema other than the bench ones, and (pristine) no tenant yet.
func verifyTarget(ctx context.Context, cl *cluster, admin *pgx.Conn, pristine bool) (identity, error) {
	conn, err := pgx.ConnectConfig(ctx, cl.target)
	if err != nil {
		return identity{}, fmt.Errorf("connect bench database: %w", err)
	}
	defer conn.Close(ctx)
	id, err := sameDatabase(ctx, cl, admin, conn)
	if err != nil {
		return identity{}, err
	}
	var marker *string
	if err := conn.QueryRow(ctx, `SELECT to_regclass('public.`+markerTable+`')::text`).Scan(&marker); err != nil || marker == nil {
		return identity{}, fmt.Errorf("database %q has no %s marker: not a bench fixture", cl.name, markerTable)
	}
	var creator string
	if err := conn.QueryRow(ctx, `SELECT created_by FROM public.`+markerTable+` LIMIT 1`).Scan(&creator); err != nil || creator != markerCreator {
		return identity{}, fmt.Errorf("database %q marker is not owned by %s", cl.name, markerCreator)
	}
	var foreign string
	if err := conn.QueryRow(ctx, `SELECT COALESCE(string_agg(nspname, ',' ORDER BY nspname), '') FROM pg_namespace
		WHERE nspname NOT LIKE 'pg\_%' AND nspname NOT IN ('information_schema','public','health_registry',$1)`, defaultSchema).Scan(&foreign); err != nil {
		return identity{}, fmt.Errorf("list schemas: %w", err)
	}
	if foreign != "" {
		return identity{}, fmt.Errorf("database %q contains foreign schemas [%s]", cl.name, foreign)
	}
	if pristine {
		var present string
		if err := conn.QueryRow(ctx, `SELECT COALESCE(string_agg(nspname, ',' ORDER BY nspname), '') FROM pg_namespace WHERE nspname IN ('health_registry',$1)`, defaultSchema).Scan(&present); err != nil {
			return identity{}, err
		}
		if present != "" {
			return identity{}, fmt.Errorf("database %q is already provisioned (%s); use --create-db to recreate it", cl.name, present)
		}
	}
	return id, nil
}

func quoteIdent(s string) string { return pgx.Identifier{s}.Sanitize() }

// loadCorpus provisions the tenant inside the verified database and imports
// the generated export through the real ImportSession.
func loadCorpus(ctx context.Context, cfg config, gen GenConfig, out io.Writer, id identity) error {
	provStart := time.Now()
	if err := provisionTenant(ctx, cfg.dsn, id, out); err != nil {
		return err
	}
	fmt.Fprintf(out, "tenant provisioned (registry, schema contract, indexes): elapsed=%s\n", time.Since(provStart).Round(time.Millisecond))

	tpool, err := guardedPool(ctx, cfg.dsn, id, defaultSchema, 8)
	if err != nil {
		return fmt.Errorf("open tenant db: %w", err)
	}
	db := storage.NewFromPool(tpool)
	defer db.Close()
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
	// The first staging error is retained: the parser flushes its final partial
	// batch after EOF and then returns nil, so closing the pipe cannot report it.
	var stageErr error
	batch := 0
	parseErr := applehealth.ParseXMLWithOptions(pr, applehealth.EmitOptions{Points: func(pts []storage.MetricPoint) {
		if stageErr != nil {
			return
		}
		batch++
		var err error
		if cfg.stageHook != nil {
			err = cfg.stageHook(batch)
		}
		if err == nil {
			err = session.AddPoints(pts)
		}
		if err != nil {
			stageErr = err
			pr.CloseWithError(err)
		}
	}})
	pr.Close()
	if stageErr != nil {
		session.Abort(stageErr)
		return fmt.Errorf("stage points (batch %d): %w", batch, stageErr)
	}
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
func provisionTenant(ctx context.Context, dsn string, id identity, out io.Writer) error {
	// Storage pools are identity-guarded on every physical connection. The
	// registry package only accepts a DSN, so its few writes are bracketed by
	// guarded checks instead (before: identity; after: the user row must be in the
	// verified database).
	bpool, err := guardedPool(ctx, dsn, id, "", 4)
	if err != nil {
		return fmt.Errorf("open bootstrap db: %w", err)
	}
	boot := storage.NewFromPool(bpool)
	defer boot.Close()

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
	var users int
	if err := bpool.QueryRow(ctx, `SELECT count(*) FROM health_registry.users WHERE username=$1`, defaultUsername).Scan(&users); err != nil || users != 1 {
		return fmt.Errorf("registry write did not land in the verified bench database (users=%d err=%v)", users, err)
	}

	if err := boot.CreateSchema(ctx, defaultSchema); err != nil {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42P06" {
			return fmt.Errorf("create schema: %w", err)
		}
	}
	tpool, err := guardedPool(ctx, dsn, id, defaultSchema, 8)
	if err != nil {
		return fmt.Errorf("open tenant db: %w", err)
	}
	db := storage.NewFromPool(tpool)
	defer db.Close()
	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		return fmt.Errorf("migrate schema contract: %w", err)
	}
	if err := db.SeedEmptyMetricCatalog(ctx); err != nil {
		return fmt.Errorf("seed metric catalog: %w", err)
	}
	return nil
}
