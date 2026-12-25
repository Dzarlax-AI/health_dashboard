package storage

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type DB struct {
	journalAccess      atomic.Pointer[journalAccess]
	patterns           patternCache
	briefingFlights    briefingFlights
	briefingEpoch      atomic.Uint64
	live               liveRefresh
	profileGraphSchema string // Set only on the isolated, read-only graph comparison handle.

	// Protected by cacheMu; durable dirty generations remain authoritative
	// after a restart. This map identifies successful inline work in this process.
	cacheAppliedGenerations map[string]uint64
	sleepRolloutTenant      bool
	servingTrace            *ServingTrace
	sleepReadinessHistoryMu sync.Mutex // caps concurrent active history reads per tenant pool
	preserveNewerIngest     bool       // a mixed receipt may be processed after a newer ordinary upload
	pool                    storagePool
	typicalBedtime          typicalBedtimeCache // report scheduler: one answer per local day
	cacheMu                 CachePriorityLock   // serializes cache writes and lets queued foreground work run first

	// repairParallelism is the lane count of RepairHistoricalDependencies
	// (0: DefaultRepairParallelism, 1: sequential). parallelRunPermit is the
	// tenant-wide permit of a parallel run; a taken permit means sequential.
	repairParallelism int
	parallelRunPermit atomic.Bool

	// maintenanceUnit is set on a maintenance unit's DB (one transaction owned by
	// the runner). Event base rates then see only the 90 days before each date,
	// as a single-date call that loads prior labels for [date-90, date-1] does,
	// even when one call covers a range, and a range writer must not replay
	// inside the unit: it returns its error so the runner's rollback ladder (or
	// a fatal exit) decides.
	maintenanceUnit bool

	// dashboardRefreshes makes the request-visible snapshot state explicit
	// without exposing the mutable cache tables. A completed snapshot remains
	// readable while this counter is non-zero.
	dashboardRefreshes atomic.Int32

	// aiRegenInFlight dedupes concurrent EnsureTodayAIInsight calls so
	// concurrent pollers (and overlapping sync callers — morning smart-retry,
	// test-notify, opportunistic ingest trigger) don't multiply provider calls.
	// Keyed by "<date>|<lang>". The LoadOrStore happens inside
	// EnsureTodayAIInsight using its own derived `today`, so the key always
	// matches the date being generated (no midnight-rollover race).
	aiRegenInFlight sync.Map

	// aiRegenLastFailAt records the wall-clock time of the last failed
	// EnsureTodayAIInsight (zero blocks saved). Keyed by date, language, and
	// exact evidence/generation hash; changed data gets its own attempt.
	// When set, the next ~5 min of identical regen attempts return the current
	// cache instead of hitting the provider again — avoids per-minute pollers
	// hammering the API during a sustained upstream outage.
	aiRegenLastFailAt sync.Map

	// morningEvidenceHook, when set by a test, adjusts every morning insight
	// evidence packet (generation and hash alike). Always nil in production.
	morningEvidenceHook func(*health.MorningInsightEvidence)

	// dailyInsightInFlight holds one overall-only coordinator per date/lang.
	// The hash is intentionally excluded: a changed snapshot replaces pending
	// work, while the durable row rejects a stale provider save.
	dailyInsightInFlight sync.Map
	workoutReaders       sync.Map // supported locale to last Activity read, scoped to this tenant
	insightWakeOnce      sync.Once
	conclusionHour       atomic.Value // the local hour AdvanceDayConclusion last handled
	insightWake          chan struct{}

	// Tests may replace these two clocks without waiting thirty real seconds.
	// Production instances leave both zero-valued and use wall time/default.
	dailyInsightNowFn      func() time.Time
	noteLocks              sync.Map // one writer per section note
	cardChecked            sync.Map // language → the last cardCheck
	heldMu                 sync.Mutex
	heldSlots              map[heldKey]heldSlot // texts that wait for the facts of the day
	factsRefreshes         uint64               // refreshes of the derived data so far
	dailyInsightDebounceFn time.Duration
}

// BeginDashboardRefresh marks a cache generation as in progress. The returned
// closer is idempotent so every background caller can defer it safely.
func (s *DB) BeginDashboardRefresh() func() {
	s.dashboardRefreshes.Add(1)
	var once sync.Once
	return func() {
		once.Do(func() { s.dashboardRefreshes.Add(-1) })
	}
}

// queryCtx returns a context with a 30-second timeout for regular queries.
func queryCtx() (context.Context, context.CancelFunc) {
	return queryCtxFrom(context.Background())
}

func queryCtxFrom(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), 30*time.Second)
}

// longCtx returns a context with a 5-minute timeout for heavy operations (backfill, aggregation).
func longCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Minute)
}

// ingestCtx bounds one point-ingest transaction. A dense history record (a
// day of second-resolution heart rate, ~100k points) can need more than the
// 5-minute longCtx; a timeout leaves the record pending and the replay would
// retry it forever while blocking the tenant's serial ingest lane. The budget
// grows with the point count and is capped at 30 minutes.
func ingestCtx(points int) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), ingestTimeout(points))
}

func ingestTimeout(points int) time.Duration {
	const (
		base     = 5 * time.Minute
		perPoint = 5 * time.Millisecond
		ceiling  = 30 * time.Minute
	)
	if points <= 0 {
		return base
	}
	if extra := time.Duration(points) * perPoint; extra < ceiling-base {
		return base + extra
	}
	return ceiling
}

// NeedsForceBackfill returns true when hourly_metrics is empty, meaning
// caches need a full rebuild.
func (s *DB) NeedsForceBackfill() bool {
	ctx, cancel := queryCtx()
	defer cancel()
	var cnt int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM hourly_metrics LIMIT 1`).Scan(&cnt); err != nil {
		log.Printf("NeedsForceBackfill: %v", err)
		return true
	}
	return cnt == 0
}

// NewWithSchema creates a DB pool that sets search_path to schema on every connection.
// This makes all unqualified table references resolve to the given schema,
// allowing the same SQL queries to serve different tenants transparently.
func NewWithSchema(ctx context.Context, connString, schema string) (*DB, error) {
	config, err := pgxpool.ParseConfig(connString)
	if err != nil {
		return nil, fmt.Errorf("parse pg config: %w", err)
	}
	// Pool budget: production Postgres has max_connections=100, shared with
	// authentik and other services. With 5 tenants × MaxConns=8 = 40 max
	// connections from tenant pools, plus the registry and graph pools.
	// MinConns=0 so idle tenants hold no backends; MaxConnIdleTime=5m
	// releases burst connections promptly.
	config.MaxConns = 8
	config.MinConns = 0
	config.MaxConnIdleTime = 5 * time.Minute
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	// Quote the schema identifier via pgx.Identifier rather than raw
	// concatenation. Production callers pass `health` / `health_tenant_b`
	// where this doesn't matter, but the same code path also runs from
	// test setup with synthesised names — keep the quoting consistent
	// with CreateSchema / DropSchema so the rule is "all DDL with a
	// dynamic name goes through Identifier.Sanitize()".
	quotedSchema := pgx.Identifier{schema}.Sanitize()
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET search_path = "+quotedSchema)
		return err
	}

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect to pg: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping pg: %w", err)
	}
	return &DB{pool: pool}, nil
}

// RestrictedTenantPoolConfig builds a tenant pool config from a credential-free
// base DSN. The caller supplies only the tenant's derived login and canonical
// schema; administrative and registry credentials never enter this path.
func RestrictedTenantPoolConfig(baseDSN, user, password, schema string) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(baseDSN)
	if err != nil {
		return nil, fmt.Errorf("parse restricted tenant config: %w", err)
	}
	config.ConnConfig.User = user
	config.ConnConfig.Password = password
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = make(map[string]string)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema
	config.AfterConnect = nil
	config.MaxConns = 8
	config.MinConns = 0
	config.MaxConnIdleTime = 5 * time.Minute
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	return config, nil
}

// NewRestrictedTenant opens a pool which authenticates as one tenant role.
func NewRestrictedTenant(ctx context.Context, baseDSN, user, password, schema string) (*DB, error) {
	config, err := RestrictedTenantPoolConfig(baseDSN, user, password, schema)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect restricted tenant pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping restricted tenant pool: %w", err)
	}
	return &DB{pool: pool, sleepRolloutTenant: true}, nil
}

// AssertIdentity proves that a restricted pool authenticated as and resolves
// unqualified names to the expected tenant identity.
func (s *DB) AssertIdentity(ctx context.Context, expectedUser, expectedSchema string) error {
	var currentUser, currentSchema string
	if err := s.pool.QueryRow(ctx, `SELECT current_user, current_schema()`).Scan(&currentUser, &currentSchema); err != nil {
		return fmt.Errorf("query database identity: %w", err)
	}
	if currentUser != expectedUser || currentSchema != expectedSchema {
		return fmt.Errorf("database identity mismatch: current_user=%q current_schema=%q", currentUser, currentSchema)
	}
	return nil
}

// EnsureAllTables creates all health schema tables if they do not exist.
// Called when provisioning a new tenant schema.
func (s *DB) EnsureAllTables() error {
	ctx, cancel := longCtx()
	defer cancel()
	return s.EnsureAllTablesContext(ctx)
}

// EnsureAllTablesContext is the caller-cancellable form used by provisioning
// and explicit fleet migrations.
func (s *DB) EnsureAllTablesContext(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS health_records (
			id                     BIGSERIAL PRIMARY KEY,
			received_at            TIMESTAMPTZ DEFAULT NOW(),
			automation_name        TEXT,
			automation_id          TEXT,
			automation_aggregation TEXT,
			automation_period      TEXT,
			session_id             TEXT,
			content_type           TEXT,
			payload                TEXT,
			processing_status      TEXT NOT NULL DEFAULT 'complete',
			processing_kind        TEXT NOT NULL DEFAULT 'all',
			processing_error       TEXT,
			processed_at           TIMESTAMPTZ
		)`,
		`CREATE TABLE IF NOT EXISTS metric_points (
			id               BIGSERIAL PRIMARY KEY,
			health_record_id BIGINT NOT NULL REFERENCES health_records(id),
			received_at      TIMESTAMPTZ DEFAULT NOW(),
			metric_name      TEXT NOT NULL,
			units            TEXT,
			date             TEXT NOT NULL,
			qty              REAL,
			source           TEXT,
			origin           TEXT NOT NULL DEFAULT 'live',
			import_run_id    BIGINT,
			source_snapshot_at TIMESTAMPTZ,
			UNIQUE(metric_name, date, source)
		)`,
		metricSourcesTableDDL,
		importRunsTableDDL,
		importRunCoverageTableDDL,
		importStagePointsTableDDL,
		importStageWorkoutsTableDDL,
		`CREATE TABLE IF NOT EXISTS minute_metrics (
			metric_name TEXT NOT NULL,
			minute      TEXT NOT NULL,
			source      TEXT NOT NULL DEFAULT '',
			avg_val     REAL NOT NULL DEFAULT 0,
			min_val     REAL NOT NULL DEFAULT 0,
			max_val     REAL NOT NULL DEFAULT 0,
			PRIMARY KEY (metric_name, minute, source)
		)`,
		`CREATE TABLE IF NOT EXISTS hourly_metrics (
			metric_name TEXT NOT NULL,
			hour        TEXT NOT NULL,
			source      TEXT NOT NULL DEFAULT '',
			avg_val     REAL NOT NULL DEFAULT 0,
			min_val     REAL NOT NULL DEFAULT 0,
			max_val     REAL NOT NULL DEFAULT 0,
			sample_count INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (metric_name, hour, source)
		)`,
		`CREATE TABLE IF NOT EXISTS dashboard_cache_snapshots (
			singleton    BOOLEAN PRIMARY KEY DEFAULT true CHECK (singleton),
			completed_at TIMESTAMPTZ NOT NULL,
			payload      JSONB NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS daily_scores (
			date              TEXT PRIMARY KEY,
			readiness         INTEGER,
			score_version     INTEGER,
			computed_at       TEXT NOT NULL DEFAULT NOW()::text,
			hrv_avg           REAL,
			rhr_avg           REAL,
			sleep_total       REAL,
			sleep_deep        REAL,
			sleep_rem         REAL,
			sleep_core        REAL,
			sleep_unspecified REAL,
			sleep_awake       REAL,
			steps             REAL,
			calories          REAL,
			exercise_min      REAL,
			spo2_avg          REAL,
			vo2_avg           REAL,
			resp_avg          REAL,
			energy_capacity     INTEGER,
			energy_eod_current  INTEGER,
			energy_drain        INTEGER,
			energy_verdict      TEXT
		)`,
		`CREATE TABLE IF NOT EXISTS settings (
			key        TEXT PRIMARY KEY,
			value      TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT NOW()::text
		)`,
		notificationDeliveriesTableDDL,
		// One row per Apple Health workout. We store summary fields only —
		// timeseries (route, per-minute HR, per-second energy) are large
		// (3000+ points for an outdoor run) and are not used by any text
		// analysis path, so they are dropped on ingest. Time-in-HR-zone is
		// pre-computed on ingest from heartRateData[] when zones are
		// configured (HEALTH_HR_ZONES_BPM env var) and stored as five
		// integer columns.
		`CREATE TABLE IF NOT EXISTS workouts (
			id                BIGSERIAL PRIMARY KEY,
			received_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			health_record_id  BIGINT REFERENCES health_records(id),
			external_id       TEXT UNIQUE NOT NULL,
			name              TEXT NOT NULL,
			start_time        TIMESTAMPTZ NOT NULL,
			end_time          TIMESTAMPTZ NOT NULL,
			duration_sec      DOUBLE PRECISION NOT NULL,
			is_indoor         BOOLEAN NOT NULL DEFAULT FALSE,
			location          TEXT,
			avg_hr_bpm        DOUBLE PRECISION,
			max_hr_bpm        DOUBLE PRECISION,
			energy_kcal       DOUBLE PRECISION,
			intensity         DOUBLE PRECISION,
			distance_km       DOUBLE PRECISION,
			avg_speed_kmh     DOUBLE PRECISION,
			max_speed_kmh     DOUBLE PRECISION,
			elevation_up_m    DOUBLE PRECISION,
			step_count_total  INTEGER,
			step_cadence_spm  DOUBLE PRECISION,
			temperature_c     DOUBLE PRECISION,
			humidity_pct      DOUBLE PRECISION,
			hr_z1_sec         INTEGER,
			hr_z2_sec         INTEGER,
			hr_z3_sec         INTEGER,
			hr_z4_sec         INTEGER,
			hr_z5_sec         INTEGER,
			origin            TEXT NOT NULL DEFAULT 'live',
			import_run_id     BIGINT,
			source_snapshot_at TIMESTAMPTZ,
			source_name       TEXT,
			pulse_source      TEXT,
			CONSTRAINT chk_workout_times CHECK (end_time >= start_time)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_workouts_start_time ON workouts (start_time DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_workouts_name ON workouts (name)`,
	}
	for _, stmt := range stmts {
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("ensure table: %w", err)
		}
	}
	return nil
}

func New(ctx context.Context, connString string) (*DB, error) {
	config, err := pgxpool.ParseConfig(connString)
	if err != nil {
		return nil, fmt.Errorf("parse pg config: %w", err)
	}
	// Pool budget — see NewWithSchema for the rationale. Single-tenant
	// gets a slightly larger budget (no second pool eating into the
	// shared max_connections=100 Postgres ceiling). MinConns=0 so idle
	// pools hold no backends.
	config.MaxConns = 12
	config.MinConns = 0
	config.MaxConnIdleTime = 5 * time.Minute
	// Disable automatic prepared statement caching — it causes lock contention
	// when multiple goroutines prepare the same statement concurrently.
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect to pg: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping pg: %w", err)
	}
	return &DB{pool: pool}, nil
}

func (s *DB) Close() {
	s.pool.Close()
}

// NewFromPool wraps an existing pgx pool in a DB handle. The caller
// transfers ownership of the pool; DB.Close will close it.
func NewFromPool(pool *pgxpool.Pool) *DB {
	return &DB{pool: pool}
}

// CreateSchema issues CREATE SCHEMA for the given name.
// Returns an error (which may be *registry-compatible ErrNeedsManualSetup via the caller)
// if the DB user lacks the necessary privileges.
//
// `name` is run through pgx.Identifier.Sanitize() so an attacker-controlled
// identifier (or a malformed one from a misconfigured caller) cannot
// inject additional DDL. Production tenants use plain ASCII names
// (`health`, `health_tenant_b`) where quoting is a no-op semantically, so
// this is a defence-in-depth change, not a behaviour change.
func (s *DB) CreateSchema(ctx context.Context, name string) error {
	ctx, cancel := queryCtx()
	defer cancel()
	_, err := s.pool.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{name}.Sanitize())
	return err
}

// DropSchema issues DROP SCHEMA … CASCADE. Exposed for test teardown
// where the pool used to create the schema is not the same pool that
// needs to drop it (the schema-pinned pool can't reach across packages).
// Production code does not call this; tenant teardown goes through
// registry.RemoveUser. Same Identifier.Sanitize() guard as CreateSchema.
func (s *DB) DropSchema(ctx context.Context, name string) error {
	ctx, cancel := queryCtx()
	defer cancel()
	_, err := s.pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+pgx.Identifier{name}.Sanitize()+" CASCADE")
	return err
}

// parseDate parses a YYYY-MM-DD string.
func parseDate(s string) (time.Time, error) {
	return time.Parse("2006-01-02", s)
}

// Record is the raw payload received from Health Auto Export.
type Record struct {
	AutomationName        string
	AutomationID          string
	AutomationAggregation string
	AutomationPeriod      string
	SessionID             string
	ContentType           string
	Payload               string
	PendingProcessing     bool
	ProcessingKind        string
}

// MetricPoint is a single parsed data point stored in metric_points.
type MetricPoint struct {
	MetricName string
	Units      string
	Date       string
	Qty        float64
	Source     string
}

// InsertRaw saves the raw payload to health_records and returns the new record ID.
// Call InsertPoints in a goroutine afterward to parse and store metric_points.
func (s *DB) InsertRaw(r Record) (int64, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.insertRawContext(ctx, r)
}

func (s *DB) insertRawContext(ctx context.Context, r Record) (int64, error) {
	var recordID int64
	status := "complete"
	if r.PendingProcessing {
		status = "pending"
	}
	if r.ProcessingKind == "" {
		r.ProcessingKind = "all"
	}
	err := s.pool.QueryRow(ctx,
		`INSERT INTO health_records
		(automation_name, automation_id, automation_aggregation, automation_period, session_id, content_type, payload, processing_status, processing_kind)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id`,
		r.AutomationName, r.AutomationID, r.AutomationAggregation,
		r.AutomationPeriod, r.SessionID, r.ContentType, r.Payload, status, r.ProcessingKind,
	).Scan(&recordID)
	return recordID, err
}

type PendingHealthRecord struct {
	ID             int64
	Payload        string
	ProcessingKind string
}

func (s *DB) PendingHealthRecords(limit int) ([]PendingHealthRecord, error) {
	if limit <= 0 || limit > 10000 {
		limit = 1000
	}
	ctx, cancel := queryCtx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT id,payload,processing_kind FROM health_records WHERE processing_status='pending' AND processing_kind<>$2 ORDER BY id LIMIT $1`, limit, sleepCandidateProcessingKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingHealthRecord
	for rows.Next() {
		var record PendingHealthRecord
		if err := rows.Scan(&record.ID, &record.Payload, &record.ProcessingKind); err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

// PendingHealthRecordsPage returns one keyset page (id > afterID, ascending) of
// pending accepted records received at or before receivedBefore. The grace
// cutoff keeps the periodic replay from racing the in-flight ingest worker.
// A page shorter than limit is the last one.
func (s *DB) PendingHealthRecordsPage(receivedBefore time.Time, afterID int64, limit int) ([]PendingHealthRecord, error) {
	if limit <= 0 || limit > 10000 {
		limit = 1000
	}
	ctx, cancel := queryCtx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT id,payload,processing_kind FROM health_records
		WHERE processing_status='pending' AND processing_kind<>$1 AND id>$2 AND received_at<=$3
		ORDER BY id LIMIT $4`, sleepCandidateProcessingKind, afterID, receivedBefore, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingHealthRecord
	for rows.Next() {
		var record PendingHealthRecord
		if err := rows.Scan(&record.ID, &record.Payload, &record.ProcessingKind); err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (s *DB) SetHealthRecordProcessing(id int64, status string, processingErr error) error {
	if status != "pending" && status != "complete" && status != "failed" {
		return errors.New("invalid health record processing status")
	}
	ctx, cancel := queryCtx()
	defer cancel()
	message := ""
	if processingErr != nil {
		message = processingErr.Error()
	}
	_, err := s.execBriefingWrite(ctx, `UPDATE health_records SET processing_status=$2,processing_error=NULLIF($3,''),processed_at=CASE WHEN $2='complete' THEN NOW() ELSE processed_at END WHERE id=$1`, id, status, message)
	return err
}

// InsertPoints upserts parsed metric_points for a previously saved health_record.
// For sleep midnight summaries: allow upward corrections up to +30%,
// but block larger jumps that indicate Health Auto Export accumulation bug.
func (s *DB) InsertPoints(recordID int64, points []MetricPoint) error {
	_, _, err := s.insertPointsWithCacheDates(recordID, points)
	return err
}

// insertPointsWithCacheDates returns the points as written, after equivalent
// renderings were rewritten to their stored text, and the affected cache dates.
func (s *DB) insertPointsWithCacheDates(recordID int64, points []MetricPoint) ([]MetricPoint, []string, error) {
	return s.insertPointsWithCacheDatesOrdered(recordID, points, s.preserveNewerIngest)
}

// insertPointsWithCacheDatesOrdered is insertPointsWithCacheDates with an
// explicit receipt-order policy: with preserveNewer, a stored value that came
// from a newer receipt is never replaced (deferred ordering).
func (s *DB) insertPointsWithCacheDatesOrdered(recordID int64, points []MetricPoint, preserveNewer bool) ([]MetricPoint, []string, error) {
	points = dropImplausiblePoints(points, "InsertPoints")
	if len(points) == 0 {
		return points, nil, nil
	}
	// Early samples of a day may belong to the day before's awake window
	// (day stress, grid rule 3): that day is marked in the journal too.
	spill := s.gridPointSpillDates(points)
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	ctx, cancel := ingestCtx(len(points))
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	state, err := lockCacheMaintenanceRow(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	if points, err = canonicalizeEquivalentPointDates(ctx, tx, recordID, points); err != nil {
		return nil, nil, err
	}
	aliases, repairs, err := insertPointsAndAliasDatesTx(ctx, tx, recordID, points, pointOrderingFor(preserveNewer))
	if err != nil {
		return nil, nil, err
	}
	dates := uniqueStepDates(append(cacheDatesFromPoints(points), aliases...))
	if err = s.recordCacheDirtyWithHRVRepairsTx(ctx, tx, state, append(append([]string(nil), dates...), spill...), repairs.hrvDates, repairs.withdrawals...); err != nil {
		return nil, nil, err
	}
	if err = refreshStepAliasDates(ctx, tx, aliases); err != nil {
		return nil, nil, err
	}
	if err = s.commitBriefingWrite(ctx, tx); err != nil {
		return nil, nil, err
	}
	return points, dates, nil
}

type ingestPointOrdering int

const (
	ordinaryPointOrdering ingestPointOrdering = iota
	deferredPointOrdering
	coveredNightOrdering
	deferredCoveredNightOrdering
)

func (s *DB) pointOrdering() ingestPointOrdering {
	return pointOrderingFor(s.preserveNewerIngest)
}

func pointOrderingFor(preserveNewer bool) ingestPointOrdering {
	if preserveNewer {
		return deferredPointOrdering
	}
	return ordinaryPointOrdering
}

// archivedSampleDateSQL keeps an archive sample under an existing rendering of
// the same instant instead of creating a second archive row.
var archivedSampleDateSQL = `COALESCE(` + equivalentStoredDateSQL("$8", "mp.source", "mp.date", "mp.units", "mp.qty", "'archive_sample'") + `,mp.date)`

// Three guards on the sleep_% UPDATE branch — all protect the cached
// per-night aggregate from being clobbered by garbage records that share
// the same (metric_name, date, source) key:
//
//  1. RingConn midnight-summary inflation (recent nights only):
//     ignore a new value that is more than 30% larger than the existing
//     one when both are non-trivial AND the existing row is from
//     RingConn AND the night is within the last 3 days. Catches the
//     RingConn 14h-night outlier pattern in real time, while still
//     allowing free upward normalisation on older "stuck" rows after
//     iOS-side bug fixes (legitimate factor-of-7 corrections were
//     blocked by the original 1.3× / 30-day / all-source guard — see
//     Todoist 6gXCG8Qgpc73J4J7 for the incident log).
//
//  2. Zero-payload overwrite: a per-day chunked re-sync from iOS may
//     emit `qty=0` for a source that has only `.inBed` / late-evening
//     samples in the chunk's window (the actual sleep block started
//     the prior evening and falls outside the chunk). The client now
//     widens the sleep predicate, but as a belt-and-suspenders we keep
//     the existing positive value if the incoming one is zero. Applies
//     to all sleep_* metrics (zero is never a legitimate update).
//
//  3. sleep_total deflation (≥50% drop) on an established record:
//     symmetric to (1) but scoped to integral sleep_total only.
//     Per-stage drops (sleep_deep / sleep_rem) of >50% can be a
//     legitimate "bad night" reading — blocking those would lock in
//     stale stage breakdowns. Concrete miss observed during a 30-day
//     chunked re-sync — chunk_K's 12h-overlap window saw the FULL ~8h
//     night for wake-up date K, then chunk_K+1's window saw only a 1h
//     afternoon nap whose wake-up also landed on date K, and the
//     latter UPSERT replaced 8.14h with 1.08h. Real total swings
//     exceed 50% vanishingly rarely — when they do, the next sync run
//     converges naturally.
//
// None of the three applies when the existing row is an Apple Health archive
// row (origin apple_health_xml or an import receipt): that row is an interval
// fragment, not a summary, and the update relabels it as live. Keeping the
// fragment's qty would turn it into the source's midnight summary. A positive
// live value replaces it; a live zero skips the whole update (qty, receipt and
// provenance stay), because relabelling the fragment would also make it a
// summary.
var upsertMetricPointSQL = `WITH archived AS (
		INSERT INTO metric_points
		    (health_record_id,metric_name,units,date,qty,source,origin,import_run_id,source_snapshot_at,quality,received_at)
		SELECT mp.health_record_id,$8,mp.units,` + archivedSampleDateSQL + `,mp.qty,mp.source,'apple_health_xml',mp.import_run_id,
		       mp.source_snapshot_at,mp.quality,mp.received_at
		FROM metric_points mp
		WHERE $8<>'' AND mp.metric_name=$2 AND mp.date=$4 AND mp.source=$6
		    AND (mp.origin='apple_health_xml' OR EXISTS (
		     SELECT 1 FROM health_records hr WHERE hr.id=mp.health_record_id AND hr.content_type IN ('apple-health-import','apple-health-import; catalog=1')))
		ON CONFLICT(metric_name,date,source) DO UPDATE SET
		    health_record_id=excluded.health_record_id, units=excluded.units, qty=excluded.qty,
		    origin=excluded.origin, import_run_id=excluded.import_run_id,
		    source_snapshot_at=excluded.source_snapshot_at, quality=excluded.quality, received_at=excluded.received_at
		WHERE COALESCE(metric_points.source_snapshot_at, '-infinity')
		      < COALESCE(excluded.source_snapshot_at, '-infinity')
	)
` + upsertLiveMetricPointSQL

// upsertLiveMetricPointSQL is upsertMetricPointSQL without the archived CTE.
// Without an archive-sample key ($8 empty) the CTE inserts nothing and the
// "$8 not empty" branch below is false, so the result is identical; leaving the CTE
// out saves most of the per-statement planning, which the simple protocol pays
// on every point.
var upsertLiveMetricPointSQL = `	INSERT INTO metric_points
		(health_record_id, metric_name, units, date, qty, source, origin, import_run_id, source_snapshot_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'live', NULL,
			CASE WHEN $7 IN (1,3) THEN COALESCE((SELECT received_at FROM health_records WHERE id=$1), NOW()) ELSE NOW() END)
		ON CONFLICT(metric_name, date, source) DO UPDATE SET
			received_at = NOW(),
			qty = CASE
				-- The guards below protect one live summary from another. An
				-- Apple Health archive row is an interval fragment, so a live
				-- value at the same key replaces its qty (aggregate contract 9
				-- would otherwise read a fragment's qty as the live summary).
				WHEN metric_points.origin = 'apple_health_xml' OR EXISTS (
				  SELECT 1 FROM health_records WHERE id=metric_points.health_record_id
				    AND content_type IN ('apple-health-import','apple-health-import; catalog=1'))
				THEN excluded.qty
				WHEN metric_points.metric_name LIKE 'sleep_%'
				  AND SUBSTRING(metric_points.date, 12, 8) = '00:00:00'
				  AND metric_points.source LIKE '%RingConn%'
				  AND SUBSTRING(metric_points.date, 1, 10) >= TO_CHAR(NOW() - INTERVAL '3 days', 'YYYY-MM-DD')
				  AND metric_points.qty > 1.0
				  AND excluded.qty > metric_points.qty * 1.3
				THEN metric_points.qty
				WHEN metric_points.metric_name LIKE 'sleep_%'
				  AND metric_points.qty > 0
				  AND excluded.qty = 0
				THEN metric_points.qty
				WHEN metric_points.metric_name = 'sleep_total'
				  AND metric_points.qty > 1.0
				  AND excluded.qty > 0
				  AND excluded.qty < metric_points.qty * 0.5
				THEN metric_points.qty
				ELSE excluded.qty
			END,
			units = excluded.units,
			health_record_id = excluded.health_record_id,
			origin = 'live',
			import_run_id = NULL,
			source_snapshot_at = excluded.source_snapshot_at
		-- A live zero never displaces a positive archive sleep fragment. A
		-- partial sync can emit 0 when its window misses the sleep block, and
		-- relabelling the fragment as live would make it a midnight summary.
		WHERE NOT (
		  metric_points.metric_name LIKE 'sleep_%' AND excluded.qty = 0 AND metric_points.qty > 0
		  AND (metric_points.origin = 'apple_health_xml' OR EXISTS (
		    SELECT 1 FROM health_records WHERE id=metric_points.health_record_id
		      AND content_type IN ('apple-health-import','apple-health-import; catalog=1')))
		) AND ($7=2 OR CASE
		  WHEN $7=3 AND metric_points.origin <> 'live' THEN false
		  WHEN $8<>'' AND EXISTS (
		   SELECT 1 FROM health_records WHERE id=$1 AND content_type='application/json; metrics-contract=2'
		  ) AND (
		   metric_points.origin='apple_health_xml' OR EXISTS (
		    SELECT 1 FROM health_records WHERE id=metric_points.health_record_id AND content_type IN ('apple-health-import','apple-health-import; catalog=1')
		   )
		  ) THEN true
		  WHEN $7 IN (1,3) OR EXISTS (SELECT 1 FROM health_records
		    WHERE id=metric_points.health_record_id AND processing_kind='sleep_candidates') THEN
		    CASE WHEN metric_points.origin='live' AND metric_points.health_record_id IS NOT NULL THEN
		      (COALESCE((SELECT received_at FROM health_records WHERE id=metric_points.health_record_id),
		                metric_points.received_at, '-infinity'), metric_points.health_record_id)
		      <= (COALESCE((SELECT received_at FROM health_records WHERE id=$1), NOW()), excluded.health_record_id)
		    ELSE COALESCE(metric_points.source_snapshot_at,
		      CASE WHEN metric_points.origin <> 'apple_health_xml' THEN metric_points.received_at END, '-infinity')
		      <= COALESCE((SELECT received_at FROM health_records WHERE id=$1), NOW())
		    END
		  ELSE true
		END)`

func insertPointsTx(ctx context.Context, tx pgx.Tx, recordID int64, points []MetricPoint, ordering ingestPointOrdering) error {
	points = dropImplausiblePoints(points, "insertPointsTx")
	previous, err := previousStepPoints(ctx, tx, points)
	if err != nil {
		return fmt.Errorf("read previous step values: %w", err)
	}
	if err := upsertPointsTx(ctx, tx, recordID, effectiveUpsertPoints(points), ordering); err != nil {
		return err
	}
	return repairLiveStepReplacements(ctx, tx, recordID, previous)
}

// upsertPointsTx runs upsertMetricPointSQL for normalized points, in order.
func upsertPointsTx(ctx context.Context, tx pgx.Tx, recordID int64, upserts []MetricPoint, ordering ingestPointOrdering) error {
	const chunkSize = 500
	for i := 0; i < len(upserts); i += chunkSize {
		end := i + chunkSize
		if end > len(upserts) {
			end = len(upserts)
		}
		chunk := upserts[i:end]
		batch := &pgx.Batch{}
		for _, p := range chunk {
			pointOrdering, archiveKey := pointUpsertParams(p, ordering)
			query := upsertMetricPointSQL
			if archiveKey == "" {
				query = upsertLiveMetricPointSQL
			}
			batch.Queue(query, recordID, p.MetricName, p.Units, p.Date, p.Qty, p.Source, pointOrdering, archiveKey)
		}
		br := tx.SendBatch(ctx, batch)
		for _, p := range chunk {
			if _, err := br.Exec(); err != nil {
				br.Close()
				return fmt.Errorf("insert point %s/%s: %w", p.MetricName, p.Date, err)
			}
		}
		if err := br.Close(); err != nil {
			return fmt.Errorf("batch close: %w", err)
		}
	}

	return nil
}

// pointUpsertParams returns the receipt-ordering ($7) and archive-sample key
// ($8) arguments of upsertMetricPointSQL for one normalized point.
func pointUpsertParams(p MetricPoint, ordering ingestPointOrdering) (int, string) {
	pointOrdering := ordering
	if ordering == ordinaryPointOrdering && (usesMetricCompatibility(p.MetricName) || usesCurrentHourlyMetric(p.MetricName)) {
		pointOrdering = deferredPointOrdering
	}
	archiveKey := ""
	if slices.Contains(overlappingArchiveSampleMetrics, p.MetricName) && len(p.Date) >= 19 && p.Date[14:19] == "00:00" {
		archiveKey = archiveSamplePrefix + p.MetricName
	}
	return int(pointOrdering), archiveKey
}

// effectiveUpsertPoints returns the normalized points to upsert, with repeated
// stored keys collapsed. A dense history day repeats one (metric, date, source)
// key dozens of times (HealthKit samples at second resolution, stored at
// minute resolution), and every repeat cost a full upsert round.
//
// Collapsing applies only to keys whose every repeat is on the live statement
// (no archive-sample key) with a quantity PostgreSQL REAL can hold. For those
// keys outside sleep_% the ON CONFLICT branch of upsertMetricPointSQL writes
// excluded.qty/units unconditionally, and its WHERE verdict depends only on
// the stored row, the receipt and the per-key ordering parameter, never on the
// incoming quantity. So the first repeat either is blocked (and so is every
// later one: the row did not change) or relabels the row as this receipt's
// live value, after which every later repeat passes and overwrites qty and
// units. The final row therefore carries the last repeat's qty and units,
// exactly as one upsert of the last repeat. received_at and source_snapshot_at
// are NOW() or the receipt time, the same for every repeat in one transaction.
// The surviving upsert keeps the position of the key's first occurrence, so
// new rows are created in the same order. Fewer upserts consume fewer
// metric_points_id_seq values, so new rows get other (smaller) ids than
// before; nothing depends on id values, only on their order, which is kept.
//
// Every repeat stays, in its original position, for:
//   - sleep_% keys (as SQL LIKE matches them): their qty guards compare the
//     incoming value with the value the previous repeat left behind;
//   - keys with an archive-sample key: each repeat runs the archived CTE, which
//     can create an archive sample even when the live update is blocked, and
//     with equivalent renderings of one instant the repeats interleave;
//   - keys with any quantity outside REAL range (or non-finite): the per-point
//     path fails the whole receipt on it, and collapsing must not turn that
//     failure into a committed write of a later repeat.
func effectiveUpsertPoints(points []MetricPoint) []MetricPoint {
	type key struct{ metric, date, source string }
	normalized := make([]MetricPoint, len(points))
	perPoint := make(map[key]bool)
	for i, p := range points {
		p = normalizeStoredMetricPoint(p)
		normalized[i] = p
		k := key{p.MetricName, p.Date, p.Source}
		if perPoint[k] {
			continue
		}
		_, archiveKey := pointUpsertParams(p, ordinaryPointOrdering)
		// SQL LIKE 'sleep_%': "sleep" and at least one more character.
		sleep := len(p.MetricName) > len("sleep") && strings.HasPrefix(p.MetricName, "sleep")
		// An archive-sample key is also written by another point's archived
		// CTE, so moving its last repeat forward would reorder it against that
		// write. Units are not part of the key: an earlier repeat whose units
		// PostgreSQL rejects must still fail the receipt, not be overwritten.
		archiveTarget := strings.HasPrefix(p.MetricName, archiveSamplePrefix)
		if sleep || archiveKey != "" || archiveTarget || !fitsPostgresReal(p.Qty) || !validPostgresText(p.Units) {
			perPoint[k] = true
		}
	}
	out := make([]MetricPoint, 0, len(normalized))
	at := make(map[key]int, len(normalized))
	for _, p := range normalized {
		k := key{p.MetricName, p.Date, p.Source}
		if perPoint[k] {
			out = append(out, p)
			continue
		}
		if i, ok := at[k]; ok {
			out[i] = p
			continue
		}
		at[k] = len(out)
		out = append(out, p)
	}
	return out
}

// validPostgresText reports whether s can be stored in a UTF8 TEXT column:
// valid UTF-8 and no NUL byte.
func validPostgresText(s string) bool {
	return utf8.ValidString(s) && strings.IndexByte(s, 0) < 0
}

// fitsPostgresReal reports whether a quantity converts to REAL without an
// overflow or underflow error. Values in the subnormal range are treated as
// not fitting (conservative: such a key simply keeps every repeat).
func fitsPostgresReal(qty float64) bool {
	if math.IsNaN(qty) || math.IsInf(qty, 0) {
		return false
	}
	abs := math.Abs(qty)
	return abs == 0 || (abs <= math.MaxFloat32 && abs >= 0x1p-126)
}

func cacheDatesFromPoints(points []MetricPoint) []string {
	dates := make(map[string]struct{})
	for _, point := range points {
		if len(point.Date) >= len("2006-01-02") {
			dates[point.Date[:len("2006-01-02")]] = struct{}{}
		}
	}
	out := make([]string, 0, len(dates))
	for date := range dates {
		out = append(out, date)
	}
	return out
}
