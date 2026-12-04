// seed_bench_tenant loads a deterministic, multi-year synthetic corpus into a
// disposable "bench" tenant for benchmarking full-tenant recompute. It writes
// raw metric_points only (via COPY); it does not run caches or scoring, so the
// recompute under test starts from raw data. Unlike seed_review_tenant it
// supports thousands of days, a production-like sample density, both DST
// offsets of the tenant timezone and late-arriving points. All values are
// synthetic.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
)

const (
	isoDate         = "2006-01-02"
	defaultUsername = "bench"
	defaultSchema   = "health_bench"
	defaultPassword = "bench-local-only"
	defaultAnchor   = "2026-12-01"
	defaultTZ       = "Europe/Belgrade"
	minDays         = 30
	maxDays         = 4000
	recordName      = "synthetic bench tenant seed"
)

type config struct {
	dbURL    string
	username string
	schema   string
	password string
	days     int
	anchor   string
	tz       string
	density  string
	seed     uint64
	lateFrac float64
	dryRun   bool
	reset    bool
}

func main() {
	var cfg config
	flag.StringVar(&cfg.dbURL, "db", os.Getenv("DATABASE_URL"), "Postgres connection string; defaults to DATABASE_URL")
	flag.StringVar(&cfg.username, "username", defaultUsername, "bench tenant username")
	flag.StringVar(&cfg.schema, "schema", defaultSchema, "bench tenant schema")
	flag.StringVar(&cfg.password, "password", defaultPassword, "password used only when creating the bench user")
	flag.IntVar(&cfg.days, "days", 3500, fmt.Sprintf("synthetic history length in days [%d, %d]", minDays, maxDays))
	flag.StringVar(&cfg.anchor, "anchor", defaultAnchor, "YYYY-MM-DD last day, or 'today' (not reproducible across days)")
	flag.StringVar(&cfg.tz, "tz", defaultTZ, "tenant-local timezone")
	flag.StringVar(&cfg.density, "density", string(DensityProd), "sample density: review | prod")
	flag.Uint64Var(&cfg.seed, "seed", 1, "deterministic RNG seed")
	flag.Float64Var(&cfg.lateFrac, "late-fraction", 0.03, "fraction of points received 2..9 days after the measured date [0,1)")
	flag.BoolVar(&cfg.dryRun, "dry-run", false, "generate and hash only; no database access")
	flag.BoolVar(&cfg.reset, "reset", true, "delete prior bench seed rows before loading")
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
	if cfg.lateFrac < 0 || cfg.lateFrac >= 1 {
		return GenConfig{}, fmt.Errorf("--late-fraction must be in [0, 1)")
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
	return GenConfig{Seed: cfg.seed, Days: cfg.days, Anchor: anchor, Loc: loc, Density: Density(cfg.density), LateFrac: cfg.lateFrac}, nil
}

func run(cfg config) error {
	gen, err := buildGen(cfg)
	if err != nil {
		return err
	}
	if cfg.username != defaultUsername || cfg.schema != defaultSchema {
		return fmt.Errorf("refusing to seed non-bench tenant %q/%q; use %s/%s", cfg.username, cfg.schema, defaultUsername, defaultSchema)
	}
	if err := registry.ValidateUsername(cfg.username); err != nil {
		return err
	}
	if err := registry.ValidateSchemaName(cfg.schema); err != nil {
		return err
	}
	fmt.Printf("bench window: %s..%s (%d days, tz=%s, density=%s, seed=%d, late=%.3f)\n",
		gen.From().Format(isoDate), gen.Anchor.Format(isoDate), cfg.days, cfg.tz, cfg.density, cfg.seed, cfg.lateFrac)

	if cfg.dryRun {
		start := time.Now()
		h := NewHasher()
		for i := 0; i < gen.Days; i++ {
			gen.GenerateDay(i, h.Add)
		}
		fmt.Printf("dry-run: rows=%d sha256=%s generated_in=%s\n", h.Rows, h.Sum(), time.Since(start).Round(time.Millisecond))
		return nil
	}
	if cfg.dbURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	if err := ensureTenant(ctx, cfg); err != nil {
		return err
	}
	pool, err := openSchemaPool(ctx, cfg.dbURL, cfg.schema)
	if err != nil {
		return err
	}
	defer pool.Close()
	if cfg.reset {
		for _, q := range []string{
			`TRUNCATE metric_points`, // bench-only schema; far faster than DELETE with indexes
			`DELETE FROM health_records WHERE automation_name = '` + recordName + `'`,
		} {
			if _, err := pool.Exec(ctx, q); err != nil {
				return fmt.Errorf("reset: %w", err)
			}
		}
	}
	if err := load(ctx, pool, gen); err != nil {
		return err
	}
	return migrateContract(ctx, cfg)
}

// load bulk-inserts health_records (one per received local day) and then all
// metric_points through COPY, reporting throughput.
func load(ctx context.Context, pool *pgxpool.Pool, gen GenConfig) error {
	loc := gen.Loc
	first := gen.From()
	nRec := gen.Days + maxLateDays + 2
	recs := make([][]any, 0, nRec)
	for k := 0; k < nRec; k++ {
		recv := midnight(first, loc, k).Add(24*time.Hour - time.Minute)
		recs = append(recs, []any{recv, recordName, "apple-health-import", fmt.Sprintf("bench day %d", k), "complete", "all", recv})
	}
	if _, err := pool.CopyFrom(ctx, pgx.Identifier{"health_records"},
		[]string{"received_at", "automation_name", "content_type", "payload", "processing_status", "processing_kind", "processed_at"},
		pgx.CopyFromRows(recs)); err != nil {
		return fmt.Errorf("copy health_records: %w", err)
	}
	rows, err := pool.Query(ctx, `SELECT id FROM health_records WHERE automation_name = $1 ORDER BY received_at`, recordName)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ids) != nRec {
		return fmt.Errorf("expected %d bench records, found %d", nRec, len(ids))
	}

	src := &copySource{gen: gen, ids: ids, first: first}
	start := time.Now()
	n, err := pool.CopyFrom(ctx, pgx.Identifier{"metric_points"},
		[]string{"health_record_id", "received_at", "metric_name", "units", "date", "qty", "source", "origin"}, src)
	if err != nil {
		return fmt.Errorf("copy metric_points: %w", err)
	}
	el := time.Since(start)
	fmt.Printf("metric_points copied: rows=%d late=%d elapsed=%s rate=%.0f rows/s\n", n, src.late, el.Round(time.Millisecond), float64(n)/el.Seconds())
	return nil
}

// copySource streams generated rows one local day at a time.
type copySource struct {
	gen   GenConfig
	ids   []int64
	first time.Time
	day   int
	buf   []Row
	pos   int
	cur   []any
	late  int
}

func (s *copySource) Next() bool {
	for s.pos >= len(s.buf) {
		if s.day >= s.gen.Days {
			return false
		}
		s.buf = s.buf[:0]
		s.pos = 0
		s.gen.GenerateDay(s.day, func(r Row) { s.buf = append(s.buf, r) })
		s.day++
	}
	r := s.buf[s.pos]
	s.pos++
	if r.Late {
		s.late++
	}
	// received local day relative to first day -> record index
	y, m, d := r.ReceivedAt.In(s.gen.Loc).Date()
	idx := int(time.Date(y, m, d, 12, 0, 0, 0, time.UTC).Sub(time.Date(s.first.Year(), s.first.Month(), s.first.Day(), 12, 0, 0, 0, time.UTC)).Hours() / 24)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(s.ids) {
		idx = len(s.ids) - 1
	}
	s.cur = []any{s.ids[idx], r.ReceivedAt, r.Metric, r.Units, r.Date, r.Qty, r.Source, "live"}
	return true
}

func (s *copySource) Values() ([]any, error) { return s.cur, nil }
func (s *copySource) Err() error             { return nil }

func openSchemaPool(ctx context.Context, dbURL, schema string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		return nil, err
	}
	config.MaxConns = 2
	quoted := pgx.Identifier{schema}.Sanitize()
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET search_path = "+quoted)
		return err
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

func ensureTenant(ctx context.Context, cfg config) error {
	reg, err := registry.New(ctx, cfg.dbURL)
	if err != nil {
		return fmt.Errorf("open registry: %w", err)
	}
	defer reg.Close()
	if err := reg.EnsureSchema(ctx); err != nil {
		return fmt.Errorf("ensure registry schema: %w", err)
	}
	user, err := reg.GetByUsername(ctx, cfg.username)
	switch {
	case err == nil:
		if user.SchemaName != cfg.schema {
			return fmt.Errorf("bench user exists with schema %q, want %q", user.SchemaName, cfg.schema)
		}
	case errors.Is(err, registry.ErrUserNotFound):
		if _, err = reg.CreateLegacyUser(ctx, registry.CreateUserReq{Username: cfg.username, SchemaName: cfg.schema, Password: cfg.password}); err != nil {
			return fmt.Errorf("create bench user: %w", err)
		}
		fmt.Printf("created bench user %s (schema %s)\n", cfg.username, cfg.schema)
	default:
		return fmt.Errorf("lookup bench user: %w", err)
	}

	bootstrap, err := storage.New(ctx, cfg.dbURL)
	if err != nil {
		return fmt.Errorf("open bootstrap db: %w", err)
	}
	defer bootstrap.Close()
	if err := bootstrap.CreateSchema(ctx, cfg.schema); err != nil {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42P06" {
			return fmt.Errorf("create schema %s: %w", cfg.schema, err)
		}
	}
	db, err := storage.NewWithSchema(ctx, cfg.dbURL, cfg.schema)
	if err != nil {
		return fmt.Errorf("open tenant db: %w", err)
	}
	defer db.Close()
	// Tables only (primary/unique keys included). The rest of the production
	// contract and its indexes are applied after the load, see migrateContract.
	if err := db.EnsureAllTablesContext(ctx); err != nil {
		return fmt.Errorf("ensure tenant tables: %w", err)
	}
	return nil
}

// migrateContract applies the production tenant provisioning path
// (MigrateSchemaContractContext: remaining contract tables, regular and
// deployment indexes such as idx_points_metric_instant, storage options, and
// contract verification) on the already-loaded schema. Building the secondary
// indexes after COPY is faster than maintaining them row by row and matches an
// offline deployment migration.
func migrateContract(ctx context.Context, cfg config) error {
	db, err := storage.NewWithSchema(ctx, cfg.dbURL, cfg.schema)
	if err != nil {
		return fmt.Errorf("open tenant db: %w", err)
	}
	defer db.Close()
	start := time.Now()
	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		return fmt.Errorf("migrate schema contract: %w", err)
	}
	if err := db.SeedEmptyMetricCatalog(ctx); err != nil {
		return fmt.Errorf("seed metric catalog: %w", err)
	}
	fmt.Printf("schema contract migrated (indexes built): elapsed=%s\n", time.Since(start).Round(time.Millisecond))
	return nil
}
