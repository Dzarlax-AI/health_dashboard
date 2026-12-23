package storage

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type columnMigration struct {
	table  string
	column string
	ddl    string
}

type indexMigration struct {
	name string
	ddl  string
}

type columnRef struct {
	table  string
	column string
}

func deploymentIndexMigrations() []indexMigration {
	return []indexMigration{
		// Supports the dashboard "updated" timestamp without scanning the
		// append-only raw payload table or treating pending/failed ingestion
		// as completed health data. This index is deliberately excluded from
		// startup DDL: the regular CREATE INDEX may block health ingestion for
		// the duration of the build. The fleet migration runs with the service
		// stopped, while tenant provisioning runs before activation.
		{"idx_health_records_completed_processed_at", `CREATE INDEX IF NOT EXISTS idx_health_records_completed_processed_at ON health_records (processed_at DESC) WHERE processing_status = 'complete' AND processed_at IS NOT NULL`},
		// Contract v26: rendering-independent observation lookup used by live
		// ingest and XML promotion (see metric_instant.go). A regular build over
		// the multi-million-row metric_points blocks writes, so it is a
		// deployment index built only while the tenant is offline.
		metricInstantIndexMigration(),
	}
}

// RetiredIndex is a legacy index that the tenant contract requires to be
// absent. Retired indexes are dropped only by MigrateSchemaContractContext.
type RetiredIndex struct {
	Name  string
	Table string
}

// TableStorageOption is a storage parameter (pg_class.reloptions entry, in
// PostgreSQL's canonical "name=value" form) that the contract requires.
type TableStorageOption struct {
	Table  string
	Option string
}

// retiredContractIndexes predate the declared contract and exist only in the
// original single-user schema. Each duplicates a declared index:
//   - idx_metric_points_name_date (metric_name, date) is a prefix of the
//     unique metric_points_metric_name_date_source_key;
//   - idx_mp_day (substring(date,1,10) DESC) duplicates idx_points_date;
//   - idx_mp_name_day (metric_name, substring(date,1,10)) is identical to
//     idx_points_metric_date.
//
// Dropping a name that does not exist is a no-op, so tenant schemas created
// from the contract are unaffected.
var retiredContractIndexes = []RetiredIndex{
	{Name: "idx_metric_points_name_date", Table: "metric_points"},
	{Name: "idx_mp_day", Table: "metric_points"},
	{Name: "idx_mp_name_day", Table: "metric_points"},
}

// RetiredColumn is a column removed from the declared contract. It is dropped
// only by MigrateSchemaContractContext (stopped-service gate or provisioning).
type RetiredColumn struct {
	Table  string
	Column string
}

// retiredContractColumns held Telegram-only data (message IDs and the Telegram
// rich HTML copy of reports); the Telegram integration was removed in v28.
// Dropping a column that does not exist is a no-op, so contract-built tenant
// schemas and re-runs are unaffected.
var retiredContractColumns = []RetiredColumn{
	{Table: "subjective_checkins", Column: "prompt_message_id"},
	{Table: "derived_metric_feedback", Column: "prompt_message_id"},
	{Table: "context_prompt_interactions", Column: "prompt_message_id"},
	{Table: "report_history", Column: "rich_body"},
}

// relaxRetiredColumnsContext keeps a not-yet-migrated (v27) schema writable by
// the current code: report_history.rich_body was NOT NULL without a default,
// but inserts no longer provide it. It only relaxes, never drops (dropping is
// offline-only), and is idempotent. The prompt_message_id columns were always
// nullable, so they need nothing.
func (s *DB) relaxRetiredColumnsContext(ctx context.Context) error {
	const ddl = `DO $$
BEGIN
	IF EXISTS (SELECT 1 FROM information_schema.columns
	            WHERE table_schema = current_schema() AND table_name = 'report_history' AND column_name = 'rich_body') THEN
		EXECUTE format('ALTER TABLE %I.report_history ALTER COLUMN rich_body DROP NOT NULL, ALTER COLUMN rich_body SET DEFAULT ''''', current_schema());
	END IF;
END $$`
	if err := s.execStartupDDLContext(ctx, ddl, ddlIndexStatementTimeout); err != nil {
		return fmt.Errorf("relax retired report_history.rich_body: %w", err)
	}
	return nil
}

// RelaxRetiredColumns is the legacy single-user startup hook for
// relaxRetiredColumnsContext. That path calls individual Ensure methods instead
// of the shared runtime schema-contract Ensure, so it must relax v27 columns
// explicitly before serving.
func (s *DB) RelaxRetiredColumns() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return s.relaxRetiredColumnsContext(ctx)
}

// dropRetiredColumnsContext drops retired columns from the current schema.
// The table name is schema-qualified so search_path can never resolve it
// elsewhere; ALTER TABLE IF EXISTS ... DROP COLUMN IF EXISTS is idempotent.
func (s *DB) dropRetiredColumnsContext(ctx context.Context) error {
	var schema string
	if err := s.pool.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		return fmt.Errorf("retired column schema lookup: %w", err)
	}
	for _, column := range retiredContractColumns {
		ddl := "ALTER TABLE IF EXISTS " + pgx.Identifier{schema, column.Table}.Sanitize() +
			" DROP COLUMN IF EXISTS " + pgx.Identifier{column.Column}.Sanitize()
		if err := s.execStartupDDLContext(ctx, ddl, ddlIndexStatementTimeout); err != nil {
			return fmt.Errorf("drop retired column %s.%s: %w", column.Table, column.Column, err)
		}
	}
	return nil
}

// contractTableStorageOptions trigger autovacuum after 2% of rows change
// instead of the 20% default. The large append-mostly tables otherwise wait
// for hundreds of thousands of dead tuples between vacuums.
var contractTableStorageOptions = []TableStorageOption{
	{Table: "metric_points", Option: "autovacuum_vacuum_scale_factor=0.02"},
	{Table: "hourly_metrics", Option: "autovacuum_vacuum_scale_factor=0.02"},
}

const (
	ddlColumnStatementTimeout = 15 * time.Second
	ddlIndexStatementTimeout  = 5 * time.Minute
	ddlLockTimeout            = "5s"
)

// EnsureIndexes creates expression indexes that speed up common queries and
// applies schema migrations that aren't part of init.sql. Safe to call on
// every startup — uses IF NOT EXISTS.
func (s *DB) EnsureIndexes() {
	ctx, cancel := longCtx()
	defer cancel()
	if err := s.EnsureIndexesContext(ctx); err != nil {
		log.Printf("EnsureIndexes: %v", err)
		return
	}
	if err := s.cleanupAbandonedImportStages(ctx, 24*time.Hour); err != nil {
		log.Printf("cleanup abandoned import staging after index migration: %v", err)
	}
}

func (s *DB) EnsureIndexesContext(ctx context.Context) error {
	tableMigrations := []string{
		importRunsTableDDL,
		importRunCoverageTableDDL,
		importStagePointsTableDDL,
		importStageWorkoutsTableDDL,
		notificationDeliveriesTableDDL,
		`CREATE TABLE IF NOT EXISTS dashboard_cache_snapshots (
			singleton    BOOLEAN PRIMARY KEY DEFAULT true CHECK (singleton),
			completed_at TIMESTAMPTZ NOT NULL,
			payload      JSONB NOT NULL
		)`,
	}
	for _, ddl := range tableMigrations {
		if err := s.execStartupDDLContext(ctx, ddl, ddlColumnStatementTimeout); err != nil {
			return fmt.Errorf("migrate table: %w", err)
		}
	}

	// Schema migrations. Kept here (not in init.sql) so existing deployments
	// pick them up without manual intervention. ADD COLUMN IF NOT EXISTS is a
	// metadata-only change in Postgres ≥ 11 — fast even on the 3.7M-row table.
	migrations := []columnMigration{
		{"import_runs", "heartbeat_at", `ALTER TABLE import_runs ADD COLUMN IF NOT EXISTS heartbeat_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`},
		{"import_runs", "lease_token", `ALTER TABLE import_runs ADD COLUMN IF NOT EXISTS lease_token UUID`},
		{"health_records", "processing_status", `ALTER TABLE health_records ADD COLUMN IF NOT EXISTS processing_status TEXT NOT NULL DEFAULT 'complete'`},
		{"health_records", "processing_kind", `ALTER TABLE health_records ADD COLUMN IF NOT EXISTS processing_kind TEXT NOT NULL DEFAULT 'all'`},
		{"health_records", "processing_error", `ALTER TABLE health_records ADD COLUMN IF NOT EXISTS processing_error TEXT`},
		{"health_records", "processed_at", `ALTER TABLE health_records ADD COLUMN IF NOT EXISTS processed_at TIMESTAMPTZ`},
		// AVG dashboard cards must retain their raw sample weights. Legacy
		// rows stay at zero and are excluded until the next cache refresh,
		// which is safer than silently returning an average of averages.
		{"hourly_metrics", "sample_count", `ALTER TABLE hourly_metrics ADD COLUMN IF NOT EXISTS sample_count INTEGER NOT NULL DEFAULT 0`},
		// quality flag for soft-suspect / hard-impossible filtering. Default
		// 'ok' so existing rows behave identically until something flips them.
		{"metric_points", "quality", `ALTER TABLE metric_points ADD COLUMN IF NOT EXISTS quality TEXT NOT NULL DEFAULT 'ok'`},
		{"metric_points", "origin", `ALTER TABLE metric_points ADD COLUMN IF NOT EXISTS origin TEXT NOT NULL DEFAULT 'live'`},
		{"metric_points", "import_run_id", `ALTER TABLE metric_points ADD COLUMN IF NOT EXISTS import_run_id BIGINT`},
		// Nullable is intentional: legacy rows fall back to received_at. A
		// volatile NOW() default would rewrite multi-million-row tables during
		// upgrade; every current writer sets the value explicitly instead.
		{"metric_points", "source_snapshot_at", `ALTER TABLE metric_points ADD COLUMN IF NOT EXISTS source_snapshot_at TIMESTAMPTZ`},
		{"workouts", "origin", `ALTER TABLE workouts ADD COLUMN IF NOT EXISTS origin TEXT NOT NULL DEFAULT 'live'`},
		{"workouts", "import_run_id", `ALTER TABLE workouts ADD COLUMN IF NOT EXISTS import_run_id BIGINT`},
		{"workouts", "source_snapshot_at", `ALTER TABLE workouts ADD COLUMN IF NOT EXISTS source_snapshot_at TIMESTAMPTZ`},
		{"workouts", "source_name", `ALTER TABLE workouts ADD COLUMN IF NOT EXISTS source_name TEXT`},
		{"workouts", "pulse_source", `ALTER TABLE workouts ADD COLUMN IF NOT EXISTS pulse_source TEXT`},
		// EnergyBank EOD snapshot columns. Capacity / current / drain are 0–100;
		// verdict is "rest" / "active_recovery" / "moderate" / "push_hard" (matches
		// EnergyBank.ActionVerdict). NULL means no snapshot was taken — the row
		// pre-dates the persistence wiring or briefing didn't run that day.
		{"daily_scores", "energy_capacity", `ALTER TABLE daily_scores ADD COLUMN IF NOT EXISTS energy_capacity INTEGER`},
		{"daily_scores", "energy_eod_current", `ALTER TABLE daily_scores ADD COLUMN IF NOT EXISTS energy_eod_current INTEGER`},
		{"daily_scores", "energy_drain", `ALTER TABLE daily_scores ADD COLUMN IF NOT EXISTS energy_drain INTEGER`},
		{"daily_scores", "energy_verdict", `ALTER TABLE daily_scores ADD COLUMN IF NOT EXISTS energy_verdict TEXT`},

		// v2.2 stress methodology — median HR over the last 3h of the
		// main sleep segment ending on this date. NOT to be confused
		// with `rhr_avg` (which is a per-day average of heart_rate —
		// see STRESS_MEASUREMENT.md §0 blocker 1). NULL until the
		// `upsertBaselineHROvernightForDate` writer runs for the date.
		{"daily_scores", "baseline_hr_overnight", `ALTER TABLE daily_scores ADD COLUMN IF NOT EXISTS baseline_hr_overnight REAL`},

		// v2.2 sustained_hr_load — §4.4 z-load integral over the awake
		// window. Per-day cache so ComputeBankForDate's 21-day SELECT
		// stays one query instead of 21·(WakeTime+Coverage+Baseline+
		// HourlySeries) round-trips. NULL when coverage gate fails
		// (<8h HR-covered awake) or baselines are still in
		// calibration; in either case the drain's β term contributes 0
		// for that day and falls back to v2.0 (kcal-only) drain.
		{"daily_scores", "sustained_hr_load", `ALTER TABLE daily_scores ADD COLUMN IF NOT EXISTS sustained_hr_load REAL`},

		// v2.2 stress_flags — §4.3 stratified flags computed alongside
		// sustained_hr_load. Currently surfaces the HR-z-derived
		// flags only: stale_stress (coverage gate fired) /
		// calibration_warmup / acute_stress (z>+2 hour exists) /
		// sustained_load (≥4h run at z>+1). Multi-channel flags
		// (illness_signature / recovery_debt /
		// parasympathetic_rebound) land in a follow-up PR.
		{"daily_scores", "stress_flags", `ALTER TABLE daily_scores ADD COLUMN IF NOT EXISTS stress_flags TEXT[]`},

		// sleep_unspecified — coarse asleep time from sources without a
		// deep/REM/core breakdown (RingConn, iPhone-only, older Apple
		// Watch). Splits the lie out of sleep_core, which used to absorb
		// it. NULL on rows that pre-date the iOS split; aggregator
		// treats NULL as 0 in sleep_total.
		{"daily_scores", "sleep_unspecified", `ALTER TABLE daily_scores ADD COLUMN IF NOT EXISTS sleep_unspecified REAL`},
	}

	existingColumns, err := s.existingColumnsContext(ctx, migrations)
	if err != nil {
		return fmt.Errorf("migrate catalog check: %w", err)
	} else {
		migrations = pendingColumnMigrations(migrations, existingColumns)
	}
	for _, migration := range migrations {
		if err := s.execStartupDDLContext(ctx, migration.ddl, ddlColumnStatementTimeout); err != nil {
			return fmt.Errorf("migrate column %s.%s: %w", migration.table, migration.column, err)
		}
	}

	indexes := []indexMigration{
		// Partial index covers the hot path — baseline reads filter quality='ok'.
		// Defined inline (not in the migration block) because it depends on the
		// quality column existing first.
		{"idx_points_quality_metric", `CREATE INDEX IF NOT EXISTS idx_points_quality_metric ON metric_points (metric_name, SUBSTRING(date,1,10)) WHERE quality = 'ok'`},

		// Speeds up GROUP BY / ORDER BY on the date part of hourly_metrics.hour
		{"idx_hourly_date", `CREATE INDEX IF NOT EXISTS idx_hourly_date ON hourly_metrics (SUBSTRING(hour,1,10))`},

		// Speeds up WHERE metric_name = $1 AND date-part queries on hourly_metrics
		{"idx_hourly_metric_date", `CREATE INDEX IF NOT EXISTS idx_hourly_metric_date ON hourly_metrics (metric_name, SUBSTRING(hour,1,10))`},

		// Speeds up GROUP BY / ORDER BY on the date part of metric_points.date
		{"idx_points_date", `CREATE INDEX IF NOT EXISTS idx_points_date ON metric_points (SUBSTRING(date,1,10))`},

		// Speeds up WHERE metric_name = $1 AND date-part queries on metric_points
		{"idx_points_metric_date", `CREATE INDEX IF NOT EXISTS idx_points_metric_date ON metric_points (metric_name, SUBSTRING(date,1,10))`},
	}
	indexes = append(indexes, importStageIndexMigrations()...)
	return s.ensureIndexMigrationsContext(ctx, indexes)
}

// EnsureDeploymentIndexesContext creates indexes whose regular PostgreSQL
// build may block tenant writes. Callers must guarantee that the tenant is not
// serving traffic: the fleet release gate stops the application first, and
// provisioning invokes this before tenant activation.
func (s *DB) EnsureDeploymentIndexesContext(ctx context.Context) error {
	return s.ensureIndexMigrationsContext(ctx, deploymentIndexMigrations())
}

// dropRetiredIndexesContext removes retired indexes from the current schema.
// DROP INDEX CONCURRENTLY cannot run inside a transaction block, so each drop
// is a single simple-protocol statement outside execStartupDDLContext. The
// name is schema-qualified so search_path can never resolve it elsewhere. An
// interrupted concurrent drop can leave an invalid index behind; it still
// matches the catalog lookup and is dropped on the next run.
func (s *DB) dropRetiredIndexesContext(ctx context.Context) error {
	for _, index := range retiredContractIndexes {
		var schema string
		err := s.pool.QueryRow(ctx, `
			SELECT ns.nspname
			  FROM pg_class ic
			  JOIN pg_namespace ns ON ns.oid=ic.relnamespace
			  JOIN pg_index idx ON idx.indexrelid=ic.oid
			  JOIN pg_class tbl ON tbl.oid=idx.indrelid
			 WHERE ns.nspname=current_schema() AND ic.relname=$1 AND tbl.relname=$2`,
			pgx.QueryExecModeSimpleProtocol, index.Name, index.Table).Scan(&schema)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("retired index catalog check %s: %w", index.Name, err)
		}
		dropCtx, cancel := context.WithTimeout(ctx, ddlIndexStatementTimeout)
		_, err = s.pool.Exec(dropCtx, "DROP INDEX CONCURRENTLY IF EXISTS "+pgx.Identifier{schema, index.Name}.Sanitize(), pgx.QueryExecModeSimpleProtocol)
		cancel()
		if err != nil {
			return fmt.Errorf("drop retired index %s: %w", index.Name, err)
		}
	}
	return nil
}

// ensureTableStorageOptionsContext applies contract storage parameters that
// are not already present. ALTER TABLE ... SET takes SHARE UPDATE EXCLUSIVE,
// which does not block reads or writes, but it still runs only on the
// deployment/provisioning path together with the other contract changes.
func (s *DB) ensureTableStorageOptionsContext(ctx context.Context) error {
	for _, option := range contractTableStorageOptions {
		present, err := s.hasTableStorageOptionContext(ctx, option)
		if err != nil {
			return fmt.Errorf("storage option catalog check %s: %w", option.Table, err)
		}
		if present {
			continue
		}
		name, value, ok := strings.Cut(option.Option, "=")
		if !ok {
			return fmt.Errorf("malformed storage option %q", option.Option)
		}
		ddl := "ALTER TABLE " + pgx.Identifier{option.Table}.Sanitize() + " SET (" + name + " = " + value + ")"
		if err := s.execStartupDDLContext(ctx, ddl, ddlColumnStatementTimeout); err != nil {
			return fmt.Errorf("set storage option %s.%s: %w", option.Table, name, err)
		}
	}
	return nil
}

func (s *DB) hasTableStorageOptionContext(ctx context.Context, option TableStorageOption) (bool, error) {
	var present bool
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE($2 = ANY(c.reloptions), false)
		  FROM pg_class c
		  JOIN pg_namespace n ON n.oid=c.relnamespace
		 WHERE n.nspname=current_schema() AND c.relname=$1 AND c.relkind IN ('r','p')`,
		pgx.QueryExecModeSimpleProtocol, option.Table, option.Option).Scan(&present)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return present, err
}

func (s *DB) ensureIndexMigrationsContext(ctx context.Context, indexes []indexMigration) error {
	existingIndexes, err := s.existingIndexesContext(ctx, indexes)
	if err != nil {
		return fmt.Errorf("ensure index catalog check: %w", err)
	} else {
		indexes = pendingIndexMigrations(indexes, existingIndexes)
	}
	for _, index := range indexes {
		if err := s.execStartupDDLContext(ctx, index.ddl, ddlIndexStatementTimeout); err != nil {
			return fmt.Errorf("ensure index %s: %w", index.name, err)
		}
	}
	return nil
}

func pendingColumnMigrations(migrations []columnMigration, existing map[columnRef]bool) []columnMigration {
	pending := make([]columnMigration, 0, len(migrations))
	for _, migration := range migrations {
		if !existing[columnRef{table: migration.table, column: migration.column}] {
			pending = append(pending, migration)
		}
	}
	return pending
}

func pendingIndexMigrations(indexes []indexMigration, existing map[string]bool) []indexMigration {
	pending := make([]indexMigration, 0, len(indexes))
	for _, index := range indexes {
		if !existing[index.name] {
			pending = append(pending, index)
		}
	}
	return pending
}

func (s *DB) existingColumns(migrations []columnMigration) (map[columnRef]bool, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.existingColumnsContext(ctx, migrations)
}

func (s *DB) existingColumnsContext(ctx context.Context, migrations []columnMigration) (map[columnRef]bool, error) {
	wanted := make(map[columnRef]bool, len(migrations))
	for _, migration := range migrations {
		wanted[columnRef{table: migration.table, column: migration.column}] = false
	}

	// New and NewWithSchema configure the pool for pgx SimpleProtocol, so
	// these startup catalog queries do not add prepared-statement churn.
	rows, err := s.pool.Query(ctx, `
		SELECT table_name, column_name
		  FROM information_schema.columns
		 WHERE table_schema = current_schema()
	`, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var ref columnRef
		if err := rows.Scan(&ref.table, &ref.column); err != nil {
			return nil, err
		}
		if _, ok := wanted[ref]; ok {
			wanted[ref] = true
		}
	}
	return wanted, rows.Err()
}

func (s *DB) existingIndexes(indexes []indexMigration) (map[string]bool, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.existingIndexesContext(ctx, indexes)
}

func (s *DB) existingIndexesContext(ctx context.Context, indexes []indexMigration) (map[string]bool, error) {
	wanted := make(map[string]bool, len(indexes))
	for _, index := range indexes {
		wanted[index.name] = false
	}

	rows, err := s.pool.Query(ctx, `
		SELECT indexname
		  FROM pg_indexes
		 WHERE schemaname = current_schema()
	`, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if _, ok := wanted[name]; ok {
			wanted[name] = true
		}
	}
	return wanted, rows.Err()
}

func (s *DB) execStartupDDL(ddl string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return s.execStartupDDLContext(ctx, ddl, timeout)
}

func (s *DB) execStartupDDLContext(parent context.Context, ddl string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	// The pool uses pgx SimpleProtocol by default; keep startup DDL out of
	// prepared-statement caching while we briefly take schema/index locks.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())

	if _, err := tx.Exec(ctx, `SELECT set_config('lock_timeout', $1, true)`, pgx.QueryExecModeSimpleProtocol, ddlLockTimeout); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, ddl, pgx.QueryExecModeSimpleProtocol); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
