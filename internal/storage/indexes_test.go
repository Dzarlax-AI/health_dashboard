package storage

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestPendingColumnMigrationsSkipsExistingColumns(t *testing.T) {
	migrations := []columnMigration{
		{table: "metric_points", column: "quality", ddl: "alter quality"},
		{table: "daily_scores", column: "stress_flags", ddl: "alter stress flags"},
		{table: "daily_scores", column: "baseline_hr_overnight", ddl: "alter baseline"},
	}
	existing := map[columnRef]bool{
		{table: "metric_points", column: "quality"}:              true,
		{table: "daily_scores", column: "baseline_hr_overnight"}: true,
	}

	pending := pendingColumnMigrations(migrations, existing)

	if len(pending) != 1 {
		t.Fatalf("len(pending) = %d, want 1", len(pending))
	}
	if pending[0].table != "daily_scores" || pending[0].column != "stress_flags" {
		t.Fatalf("pending[0] = %s.%s, want daily_scores.stress_flags", pending[0].table, pending[0].column)
	}
}

func TestPendingIndexMigrationsSkipsExistingIndexes(t *testing.T) {
	indexes := []indexMigration{
		{name: "idx_points_quality_metric", ddl: "create quality index"},
		{name: "idx_hourly_date", ddl: "create hourly date index"},
		{name: "idx_points_metric_date", ddl: "create points metric date index"},
	}
	existing := map[string]bool{
		"idx_points_quality_metric": true,
		"idx_points_metric_date":    true,
	}

	pending := pendingIndexMigrations(indexes, existing)

	if len(pending) != 1 {
		t.Fatalf("len(pending) = %d, want 1", len(pending))
	}
	if pending[0].name != "idx_hourly_date" {
		t.Fatalf("pending[0].name = %q, want idx_hourly_date", pending[0].name)
	}
}

func TestDeploymentIndexDefinition(t *testing.T) {
	indexes := deploymentIndexMigrations()
	if len(indexes) != 2 {
		t.Fatalf("deployment indexes = %d, want 2", len(indexes))
	}
	if instant := indexes[1]; instant.name != metricPointInstantIndex ||
		!strings.Contains(instant.ddl, "ON metric_points (metric_name, ") || strings.Contains(instant.ddl, "::timestamp") {
		// A text::timestamp(tz) cast is only STABLE and cannot be indexed.
		t.Fatalf("instant deployment index = %q: %s", instant.name, instant.ddl)
	}
	index := indexes[0]
	if index.name != "idx_health_records_completed_processed_at" {
		t.Fatalf("deployment index = %q", index.name)
	}
	for _, fragment := range []string{
		"processed_at DESC",
		"processing_status = 'complete'",
		"processed_at IS NOT NULL",
	} {
		if !strings.Contains(index.ddl, fragment) {
			t.Fatalf("deployment index DDL missing %q: %s", fragment, index.ddl)
		}
	}
}

func TestEnsureIndexesIntegration_CreatesAndSkipsTenantDDL(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()

	requiredTables := []string{
		"import_runs",
		"import_run_coverage",
		"import_stage_points",
		"import_stage_workouts",
	}
	requiredColumns := []columnRef{
		{table: "import_runs", column: "heartbeat_at"},
		{table: "import_runs", column: "lease_token"},
		{table: "metric_points", column: "quality"},
		{table: "daily_scores", column: "energy_capacity"},
		{table: "daily_scores", column: "energy_eod_current"},
		{table: "daily_scores", column: "energy_drain"},
		{table: "daily_scores", column: "energy_verdict"},
		{table: "daily_scores", column: "baseline_hr_overnight"},
		{table: "daily_scores", column: "sustained_hr_load"},
		{table: "daily_scores", column: "stress_flags"},
		{table: "daily_scores", column: "sleep_unspecified"},
	}
	requiredIndexes := []indexMigration{
		{name: "idx_points_quality_metric"},
		{name: "idx_hourly_date"},
		{name: "idx_hourly_metric_date"},
		{name: "idx_points_date"},
		{name: "idx_points_metric_date"},
		{name: "idx_import_stage_points_dedup"},
		{name: "idx_import_stage_points_coverage"},
		{name: "idx_import_stage_workouts_dedup"},
		{name: "idx_import_stage_workouts_synthetic"},
	}

	// First run: should create any missing startup DDL for this tenant schema.
	db.EnsureIndexes()

	for _, table := range requiredTables {
		if !tableExists(t, db, table) {
			t.Fatalf("required table missing after EnsureAllTables/EnsureIndexes: %s", table)
		}
	}

	columns, err := db.existingColumns(columnMigrationsFromRefs(requiredColumns))
	if err != nil {
		t.Fatalf("existingColumns: %v", err)
	}
	for _, ref := range requiredColumns {
		if !columns[ref] {
			t.Fatalf("required column missing after EnsureIndexes: %s.%s", ref.table, ref.column)
		}
	}

	indexes, err := db.existingIndexes(requiredIndexes)
	if err != nil {
		t.Fatalf("existingIndexes: %v", err)
	}
	for _, index := range requiredIndexes {
		if !indexes[index.name] {
			t.Fatalf("required index missing after EnsureIndexes: %s", index.name)
		}
	}

	// Run a second time against the already-current tenant schema. The
	// catalog precheck should skip all idempotent DDL and still return cleanly.
	db.EnsureIndexes()
}

func TestRuntimeEnsureSkipsDeploymentIndexAndMigrationCreatesIt(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()

	ctx := t.Context()
	const name = "idx_health_records_completed_processed_at"
	if _, err := db.pool.Exec(ctx, "DROP INDEX "+name); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.MigrateSchemaContractContext(context.Background()); err != nil {
			t.Errorf("restore deployment index: %v", err)
		}
	}()

	if err := db.EnsureIndexesContext(ctx); err != nil {
		t.Fatalf("runtime index ensure: %v", err)
	}
	indexes, err := db.existingIndexesContext(ctx, []indexMigration{{name: name}})
	if err != nil {
		t.Fatal(err)
	}
	if indexes[name] {
		t.Fatal("runtime index ensure built deployment-only index")
	}
	if err := db.EnsureSchemaContractContext(ctx); err == nil {
		t.Fatal("runtime schema gate accepted a missing deployment index")
	}
	indexes, err = db.existingIndexesContext(ctx, []indexMigration{{name: name}})
	if err != nil {
		t.Fatal(err)
	}
	if indexes[name] {
		t.Fatal("runtime schema gate built deployment-only index")
	}

	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		t.Fatalf("explicit schema migration: %v", err)
	}
	indexes, err = db.existingIndexesContext(ctx, []indexMigration{{name: name}})
	if err != nil {
		t.Fatal(err)
	}
	if !indexes[name] {
		t.Fatal("explicit schema migration did not build deployment index")
	}
}

func TestEnsureIndexesIntegration_UpgradesLegacyImportRunsLeaseColumns(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()

	ctx, cancel := queryCtx()
	defer cancel()
	if _, err := db.pool.Exec(ctx, `ALTER TABLE import_runs DROP COLUMN IF EXISTS heartbeat_at, DROP COLUMN IF EXISTS lease_token`); err != nil {
		t.Fatalf("downgrade import_runs fixture: %v", err)
	}
	verifyCtx, cancelVerify := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelVerify()
	if err := db.VerifyProvisionedSchemaContext(verifyCtx); err == nil || !strings.Contains(err.Error(), "column:import_runs.heartbeat_at") || !strings.Contains(err.Error(), "column:import_runs.lease_token") {
		t.Fatalf("schema verifier did not report missing import lease columns: %v", err)
	}

	db.EnsureIndexes()
	wanted := []columnRef{{table: "import_runs", column: "heartbeat_at"}, {table: "import_runs", column: "lease_token"}}
	columns, err := db.existingColumns(columnMigrationsFromRefs(wanted))
	if err != nil {
		t.Fatalf("existingColumns: %v", err)
	}
	for _, ref := range wanted {
		if !columns[ref] {
			t.Fatalf("legacy import_runs upgrade did not add %s", ref.column)
		}
	}
}

func tableExists(t *testing.T, db *DB, table string) bool {
	t.Helper()
	ctx, cancel := queryCtx()
	defer cancel()
	var exists bool
	if err := db.pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
		t.Fatalf("check table %s: %v", table, err)
	}
	return exists
}

func columnMigrationsFromRefs(refs []columnRef) []columnMigration {
	migrations := make([]columnMigration, 0, len(refs))
	for _, ref := range refs {
		migrations = append(migrations, columnMigration{table: ref.table, column: ref.column})
	}
	return migrations
}

func TestMigrateSchemaContractDropsRetiredIndexesAndSetsStorageOptions(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()

	ctx := t.Context()
	var schema string
	if err := db.pool.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	// A same-named index in another schema must survive: drops are qualified
	// with the tenant's own schema.
	const decoySchema = "retired_index_decoy"
	if _, err := db.pool.Exec(ctx, `DROP SCHEMA IF EXISTS `+decoySchema+` CASCADE; CREATE SCHEMA `+decoySchema+`; CREATE TABLE `+decoySchema+`.metric_points (metric_name text, date text); CREATE INDEX idx_mp_day ON `+decoySchema+`.metric_points (date)`); err != nil {
		t.Fatalf("create decoy schema: %v", err)
	}
	defer func() {
		if _, err := db.pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+decoySchema+` CASCADE`); err != nil {
			t.Errorf("drop decoy schema: %v", err)
		}
	}()

	// Recreate the legacy single-user schema state.
	legacy := `
		CREATE INDEX idx_metric_points_name_date ON metric_points (metric_name, date);
		CREATE INDEX idx_mp_day ON metric_points (SUBSTRING(date,1,10) DESC);
		CREATE INDEX idx_mp_name_day ON metric_points (metric_name, SUBSTRING(date,1,10));
		ALTER TABLE metric_points RESET (autovacuum_vacuum_scale_factor);
		ALTER TABLE hourly_metrics RESET (autovacuum_vacuum_scale_factor);`
	if _, err := db.pool.Exec(ctx, legacy); err != nil {
		t.Fatalf("create legacy indexes: %v", err)
	}
	defer func() {
		if err := db.MigrateSchemaContractContext(context.Background()); err != nil {
			t.Errorf("restore contract: %v", err)
		}
	}()

	err := db.VerifySchemaContractContext(ctx)
	for _, want := range []string{
		"retired-index-present:idx_metric_points_name_date",
		"retired-index-present:idx_mp_day",
		"retired-index-present:idx_mp_name_day",
		"table-option:metric_points:autovacuum_vacuum_scale_factor=0.02",
		"table-option:hourly_metrics:autovacuum_vacuum_scale_factor=0.02",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("verify before migration = %v, want it to report %s", err, want)
		}
	}

	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		t.Fatalf("migrate legacy schema: %v", err)
	}
	assertRetiredIndexesGone(t, db, schema)
	for _, option := range contractTableStorageOptions {
		present, err := db.hasTableStorageOptionContext(ctx, option)
		if err != nil {
			t.Fatal(err)
		}
		if !present {
			t.Fatalf("storage option %s %s missing after migration", option.Table, option.Option)
		}
	}
	var decoyPresent bool
	if err := db.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname=$1 AND indexname='idx_mp_day')`, decoySchema).Scan(&decoyPresent); err != nil {
		t.Fatal(err)
	}
	if !decoyPresent {
		t.Fatal("migration dropped a same-named index in another schema")
	}

	// A contract-built tenant schema never had the legacy indexes; a second
	// migration must be a clean no-op.
	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		t.Fatalf("migrate tenant-like schema: %v", err)
	}
	assertRetiredIndexesGone(t, db, schema)
	if err := db.EnsureSchemaContractContext(ctx); err != nil {
		t.Fatalf("runtime schema gate after migration: %v", err)
	}
}

func assertRetiredIndexesGone(t *testing.T, db *DB, schema string) {
	t.Helper()
	for _, index := range retiredContractIndexes {
		var present bool
		if err := db.pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname=$1 AND indexname=$2)`, schema, index.Name).Scan(&present); err != nil {
			t.Fatal(err)
		}
		if present {
			t.Fatalf("retired index %s still present in %s", index.Name, schema)
		}
	}
}
