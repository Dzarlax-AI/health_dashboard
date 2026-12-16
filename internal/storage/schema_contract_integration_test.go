package storage

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestVerifySchemaContractContextHonorsCancellation(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := db.VerifySchemaContractContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled verification error=%v", err)
	}
}

func TestEnsureSchemaContractContextHonorsCancellation(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := db.EnsureSchemaContractContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ensure error=%v", err)
	}
}

func TestMigrateSchemaContractContextHonorsCancellation(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := db.MigrateSchemaContractContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled migration error=%v", err)
	}
}

func TestEnsureSchemaContractIgnoresImportHousekeepingFailure(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	if _, err := db.pool.Exec(ctx, `
		CREATE FUNCTION reject_stage_cleanup() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'cleanup blocked by fixture'; END $$;
		CREATE TRIGGER reject_stage_cleanup BEFORE DELETE ON import_stage_points
		FOR EACH STATEMENT EXECUTE FUNCTION reject_stage_cleanup();
		INSERT INTO import_runs(origin,source_name,started_at,snapshot_at,status,heartbeat_at)
		VALUES('fixture','fixture',NOW()-INTERVAL '3 days',NOW()-INTERVAL '3 days','running',NOW()-INTERVAL '3 days')`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.pool.Exec(ctx, `DROP TRIGGER reject_stage_cleanup ON import_stage_points; DROP FUNCTION reject_stage_cleanup()`); err != nil {
			t.Errorf("remove fixture trigger: %v", err)
		}
	}()
	if err := db.EnsureSchemaContractContext(ctx); err != nil {
		t.Fatalf("contract migration was coupled to best-effort import cleanup: %v", err)
	}
}

func TestEnsureSchemaContractDoesNotCreatePartialSleepFeatureSchema(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	// Reproduce the production-shaped halfway state: Phase A's first two
	// tables exist under the old v9 marker, while the later Phase C tables do
	// not. A normal restart must fail closed and leave that state untouched;
	// only the stopped-service migration may complete the whole contract.
	for _, table := range []string{
		"sleep_duration_balance_snapshot",
		"sleep_goal",
		"completed_sleep_episode",
		"sleep_period_coverage",
		"ai_generation_status",
		"report_delivery_attempts",
		"report_history",
	} {
		if _, err := db.pool.Exec(ctx, "DROP TABLE "+table+" CASCADE"); err != nil {
			t.Fatalf("drop %s: %v", table, err)
		}
	}
	if err := db.EnsureSchemaContractContext(ctx); err == nil {
		t.Fatal("runtime schema ensure unexpectedly accepted an incomplete sleep feature contract")
	}
	for _, table := range []string{"completed_night_sleep", "night_sleep_coverage_commitments"} {
		var exists bool
		if err := db.pool.QueryRow(ctx, "SELECT to_regclass(current_schema() || '.' || $1) IS NOT NULL", table).Scan(&exists); err != nil {
			t.Fatalf("inspect %s: %v", table, err)
		}
		if !exists {
			t.Fatalf("runtime schema ensure removed existing partial table %s", table)
		}
	}
	for _, table := range []string{"sleep_period_coverage", "completed_sleep_episode", "sleep_goal", "sleep_duration_balance_snapshot", "ai_generation_status", "report_history", "report_delivery_attempts"} {
		var exists bool
		if err := db.pool.QueryRow(ctx, "SELECT to_regclass(current_schema() || '.' || $1) IS NOT NULL", table).Scan(&exists); err != nil {
			t.Fatalf("inspect %s: %v", table, err)
		}
		if exists {
			t.Fatalf("runtime schema ensure created missing partial table %s", table)
		}
	}
	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		t.Fatalf("explicit migration did not restore full sleep feature contract: %v", err)
	}
}

func TestVerifySchemaContractRejectsViewSpoofingRequiredTable(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	defer func() {
		ctx := context.Background()
		_, _ = db.pool.Exec(ctx, `DROP VIEW IF EXISTS auth_sessions`)
		if err := db.EnsureAuthSessionsTableContext(ctx); err != nil {
			t.Errorf("restore auth_sessions: %v", err)
		}
	}()
	ctx := t.Context()
	if _, err := db.pool.Exec(ctx, `DROP TABLE auth_sessions CASCADE`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `CREATE VIEW auth_sessions AS SELECT ''::text AS id_hash, NOW() AS created_at, NOW() AS expires_at, NULL::timestamptz AS last_seen_at`); err != nil {
		t.Fatal(err)
	}
	if err := db.VerifySchemaContractContext(ctx); err == nil || !strings.Contains(err.Error(), "relation kind differs") {
		t.Fatalf("view spoof verification error=%v", err)
	}
}

func TestVerifySchemaContractRejectsWrongIndexDefinition(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	defer func() {
		ctx := context.Background()
		_, _ = db.pool.Exec(ctx, `DROP INDEX IF EXISTS idx_auth_sessions_expires`)
		if err := db.EnsureAuthSessionsTableContext(ctx); err != nil {
			t.Errorf("restore auth_sessions index: %v", err)
		}
	}()
	ctx := t.Context()
	if _, err := db.pool.Exec(ctx, `DROP INDEX idx_auth_sessions_expires`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `CREATE INDEX idx_auth_sessions_expires ON auth_sessions (last_seen_at)`); err != nil {
		t.Fatal(err)
	}
	if err := db.VerifySchemaContractContext(ctx); err == nil || !strings.Contains(err.Error(), "index definition differs") {
		t.Fatalf("wrong-index verification error=%v", err)
	}
}

func TestVerifySchemaContractRejectsWrongPartialIndexLiteralCase(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	defer func() {
		ctx := context.Background()
		_, _ = db.pool.Exec(ctx, `DROP INDEX IF EXISTS idx_points_quality_metric`)
		if err := db.EnsureIndexesContext(ctx); err != nil {
			t.Errorf("restore quality index: %v", err)
		}
	}()
	ctx := t.Context()
	if _, err := db.pool.Exec(ctx, `DROP INDEX idx_points_quality_metric`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `CREATE INDEX idx_points_quality_metric ON metric_points (metric_name, SUBSTRING(date,1,10)) WHERE quality = 'OK'`); err != nil {
		t.Fatal(err)
	}
	if err := db.VerifySchemaContractContext(ctx); err == nil || !strings.Contains(err.Error(), "index definition differs") {
		t.Fatalf("wrong partial-index literal verification error=%v", err)
	}
}

func TestVerifySchemaContractRejectsWrongHealthRecordsFreshnessIndex(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	const name = "idx_health_records_completed_processed_at"
	if _, err := db.pool.Exec(ctx, `DROP INDEX `+name); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = db.pool.Exec(context.Background(), `DROP INDEX IF EXISTS `+name)
		if err := db.MigrateSchemaContractContext(context.Background()); err != nil {
			t.Errorf("restore freshness index: %v", err)
		}
	}()
	if _, err := db.pool.Exec(ctx, `CREATE INDEX `+name+` ON health_records (processed_at)`); err != nil {
		t.Fatal(err)
	}
	if err := db.VerifySchemaContractContext(ctx); err == nil || !strings.Contains(err.Error(), "index definition differs") {
		t.Fatalf("wrong freshness-index verification error=%v", err)
	}
}

func TestVerifySchemaContractRejectsWrongRuntimeColumnShape(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	if _, err := db.pool.Exec(ctx, `ALTER TABLE target_snapshots ALTER COLUMN formula_version TYPE bigint`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.pool.Exec(context.Background(), `ALTER TABLE target_snapshots ALTER COLUMN formula_version TYPE integer USING formula_version::integer`); err != nil {
			t.Errorf("restore target_snapshots.formula_version: %v", err)
		}
	}()
	if err := db.VerifySchemaContractContext(ctx); err == nil || !strings.Contains(err.Error(), "column definition differs") {
		t.Fatalf("wrong column shape verification error=%v", err)
	}
}

func TestVerifySchemaContractRejectsWrongArrayElementType(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	if _, err := db.pool.Exec(ctx, `ALTER TABLE daily_scores ALTER COLUMN stress_flags TYPE integer[] USING NULL::integer[]`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.pool.Exec(context.Background(), `ALTER TABLE daily_scores ALTER COLUMN stress_flags TYPE text[] USING NULL::text[]`); err != nil {
			t.Errorf("restore daily_scores.stress_flags: %v", err)
		}
	}()
	if err := db.VerifySchemaContractContext(ctx); err == nil || !strings.Contains(err.Error(), "column definition differs") {
		t.Fatalf("wrong array element type verification error=%v", err)
	}
}

func TestVerifySchemaContractRejectsWrongCompositeConflictKey(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	if _, err := db.pool.Exec(ctx, `ALTER TABLE target_snapshots DROP CONSTRAINT target_snapshots_pkey, ADD UNIQUE (date, sub_score)`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.pool.Exec(context.Background(), `
			ALTER TABLE target_snapshots
				DROP CONSTRAINT IF EXISTS target_snapshots_date_sub_score_key,
				ADD CONSTRAINT target_snapshots_pkey PRIMARY KEY (date, sub_score, target_kind)`); err != nil {
			t.Errorf("restore target_snapshots conflict key: %v", err)
		}
	}()
	if err := db.VerifySchemaContractContext(ctx); err == nil || !strings.Contains(err.Error(), "primary or unique constraint differs") {
		t.Fatalf("wrong composite key verification error=%v", err)
	}
}

func TestVerifySchemaContractRejectsMalformedBootstrapTuple(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	if _, err := db.pool.Exec(ctx, `UPDATE source_epochs SET confirmed=false WHERE epoch_id=$1`, InitialSourceEpoch); err != nil {
		t.Fatal(err)
	}
	if err := db.VerifySchemaContractContext(ctx); err == nil || !strings.Contains(err.Error(), "required row is missing") {
		t.Fatalf("malformed bootstrap tuple verification error=%v", err)
	}
}

func TestVerifySchemaContractAcceptsProductionShapedSourceEpochs(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	const (
		nextEpoch      = "contract_v4_next"
		temporaryEpoch = "contract_v4_renamed_initial"
	)
	t.Cleanup(func() {
		cleanupCtx := context.Background()
		_, _ = db.pool.Exec(cleanupCtx, `DELETE FROM source_epochs WHERE epoch_id=$1`, nextEpoch)
		_, _ = db.pool.Exec(cleanupCtx, `UPDATE source_epochs SET epoch_id=$2 WHERE epoch_id=$1`, temporaryEpoch, InitialSourceEpoch)
		_, _ = db.pool.Exec(cleanupCtx, `
			UPDATE source_epochs
			   SET start_date='2014-01-01', end_date=NULL, kind=$2,
			       description='pre-redesign baseline; covers all historical data prior to the first detected epoch boundary',
			       detected_by=$3, confirmed=true
			 WHERE epoch_id=$1`, InitialSourceEpoch, SourceEpochKindIngest, DetectedByManual)
	})
	if _, err := db.pool.Exec(ctx, `
		UPDATE source_epochs
		   SET end_date='2025-12-31', description='closed after a production source transition',
		       detected_by='automatic'
		 WHERE epoch_id=$1;
		INSERT INTO source_epochs(epoch_id,start_date,end_date,kind,description,detected_by,confirmed)
		VALUES($2,'2026-01-01',NULL,$3,'current production epoch','automatic',true)`,
		InitialSourceEpoch, nextEpoch, SourceEpochKindIngest); err != nil {
		t.Fatal(err)
	}
	if err := db.VerifySchemaContractContext(ctx); err != nil {
		t.Fatalf("production-shaped source epochs rejected: %v", err)
	}

	t.Run("epoch id", func(t *testing.T) {
		if _, err := db.pool.Exec(ctx, `UPDATE source_epochs SET epoch_id=$2 WHERE epoch_id=$1`, InitialSourceEpoch, temporaryEpoch); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.pool.Exec(context.Background(), `UPDATE source_epochs SET epoch_id=$2 WHERE epoch_id=$1`, temporaryEpoch, InitialSourceEpoch); err != nil {
				t.Errorf("restore initial epoch id: %v", err)
			}
		}()
		if err := db.VerifySchemaContractContext(ctx); err == nil || !strings.Contains(err.Error(), "required row is missing") {
			t.Fatalf("stable-field mutation verification error=%v", err)
		}
	})

	for _, test := range []struct {
		name    string
		column  string
		value   any
		restore any
	}{
		{name: "start date", column: "start_date", value: "2014-01-02", restore: "2014-01-01"},
		{name: "kind", column: "kind", value: "physiology_epoch", restore: SourceEpochKindIngest},
		{name: "confirmed", column: "confirmed", value: false, restore: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			query := `UPDATE source_epochs SET ` + pgx.Identifier{test.column}.Sanitize() + `=$2 WHERE epoch_id=$1`
			if _, err := db.pool.Exec(ctx, query, InitialSourceEpoch, test.value); err != nil {
				t.Fatal(err)
			}
			if err := db.VerifySchemaContractContext(ctx); err == nil || !strings.Contains(err.Error(), "required row is missing") {
				t.Fatalf("stable-field mutation verification error=%v", err)
			}
			if _, err := db.pool.Exec(ctx, query, InitialSourceEpoch, test.restore); err != nil {
				t.Fatalf("restore stable field: %v", err)
			}
		})
	}
}

func TestEnsureTenantIdentityUpgradesLegacyMarker(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	_, _ = db.pool.Exec(ctx, `DROP TABLE IF EXISTS __tenant_identity`)
	t.Cleanup(func() { _, _ = db.pool.Exec(context.Background(), `DROP TABLE IF EXISTS __tenant_identity`) })
	if _, err := db.pool.Exec(ctx, `CREATE TABLE __tenant_identity (singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton), tenant_id uuid NOT NULL, operation_id uuid NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	tenantID, operationID := uuid.New(), uuid.New()
	if _, err := db.pool.Exec(ctx, `INSERT INTO __tenant_identity(tenant_id,operation_id) VALUES($1,$2)`, tenantID, operationID); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureTenantIdentity(ctx, tenantID, operationID); err != nil {
		t.Fatalf("upgrade legacy marker: %v", err)
	}
	if err := db.EnsureTenantIdentity(ctx, tenantID, operationID); err != nil {
		t.Fatalf("idempotent marker ensure: %v", err)
	}
	marker, err := db.ReadTenantIdentity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if marker.TenantID != tenantID || marker.OperationID != operationID || marker.SchemaContractVersion != SchemaContractVersion || marker.SchemaContractChecksum != SchemaContractChecksum() {
		t.Fatalf("upgraded marker = %+v", marker)
	}
	if err := RestoreTenantIdentityMarkerContract(ctx, db.pool, "", tenantID, operationID, SchemaContractState{}); err != nil {
		t.Fatalf("restore legacy NULL contract marker: %v", err)
	}
	if err := RestoreTenantIdentityMarkerContract(ctx, db.pool, "", tenantID, operationID, SchemaContractState{}); err != nil {
		t.Fatalf("retry restore legacy NULL contract marker: %v", err)
	}
	var restoredVersion *int
	var restoredChecksum *string
	if err := db.pool.QueryRow(ctx, `SELECT schema_contract_version,schema_contract_checksum FROM __tenant_identity WHERE singleton=true`).Scan(&restoredVersion, &restoredChecksum); err != nil {
		t.Fatal(err)
	}
	if restoredVersion != nil || restoredChecksum != nil {
		t.Fatalf("restored marker contract = %v/%v, want NULL/NULL", restoredVersion, restoredChecksum)
	}
	if err := MigrateTenantIdentityMarker(ctx, db.pool, "", tenantID, operationID, SchemaContractState{}); err != nil {
		t.Fatalf("reapply marker after NULL rollback: %v", err)
	}
}

func TestRestoreTenantIdentityMarkerContractRetriesOlderVersion(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	_, _ = db.pool.Exec(ctx, `DROP TABLE IF EXISTS __tenant_identity`)
	t.Cleanup(func() { _, _ = db.pool.Exec(context.Background(), `DROP TABLE IF EXISTS __tenant_identity`) })
	tenantID, operationID := uuid.New(), uuid.New()
	if err := db.EnsureTenantIdentity(ctx, tenantID, operationID); err != nil {
		t.Fatal(err)
	}
	olderVersion, olderChecksum := SchemaContractVersion-1, strings.Repeat("a", 64)
	restore := SchemaContractState{Version: &olderVersion, Checksum: &olderChecksum}
	if err := RestoreTenantIdentityMarkerContract(ctx, db.pool, "", tenantID, operationID, restore); err != nil {
		t.Fatalf("restore older marker contract: %v", err)
	}
	if err := RestoreTenantIdentityMarkerContract(ctx, db.pool, "", tenantID, operationID, restore); err != nil {
		t.Fatalf("retry restore older marker contract: %v", err)
	}
}

func TestEnsureTenantIdentityRejectsIdentityMismatch(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	_, _ = db.pool.Exec(ctx, `DROP TABLE IF EXISTS __tenant_identity`)
	t.Cleanup(func() { _, _ = db.pool.Exec(context.Background(), `DROP TABLE IF EXISTS __tenant_identity`) })
	tenantID, operationID := uuid.New(), uuid.New()
	if err := db.EnsureTenantIdentity(ctx, tenantID, operationID); err != nil {
		t.Fatalf("create canonical marker: %v", err)
	}
	if err := db.EnsureTenantIdentity(ctx, uuid.New(), operationID); err == nil {
		t.Fatal("marker ensure accepted a different tenant identity")
	}
	if err := db.EnsureTenantIdentity(ctx, tenantID, uuid.New()); err == nil {
		t.Fatal("marker ensure accepted a different provisioning operation")
	}
}

func TestEnsureTenantIdentityRejectsNonLegacyContractMismatch(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	_, _ = db.pool.Exec(ctx, `DROP TABLE IF EXISTS __tenant_identity`)
	t.Cleanup(func() { _, _ = db.pool.Exec(context.Background(), `DROP TABLE IF EXISTS __tenant_identity`) })
	tenantID, operationID := uuid.New(), uuid.New()
	if err := db.EnsureTenantIdentity(ctx, tenantID, operationID); err != nil {
		t.Fatal(err)
	}
	for name, values := range map[string][2]any{
		"stale":            {SchemaContractVersion - 1, strings.Repeat("a", 64)},
		"newer":            {SchemaContractVersion + 1, SchemaContractChecksum()},
		"partial version":  {nil, SchemaContractChecksum()},
		"partial checksum": {SchemaContractVersion, nil},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := db.pool.Exec(ctx, `DROP TABLE IF EXISTS __tenant_identity`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.pool.Exec(ctx, `CREATE TABLE __tenant_identity(singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),tenant_id uuid NOT NULL,operation_id uuid NOT NULL,schema_contract_version integer,schema_contract_checksum text)`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.pool.Exec(ctx, `INSERT INTO __tenant_identity(tenant_id,operation_id,schema_contract_version,schema_contract_checksum) VALUES($1,$2,$3,$4)`, tenantID, operationID, values[0], values[1]); err != nil {
				t.Fatal(err)
			}
			if err := db.EnsureTenantIdentity(ctx, tenantID, operationID); err == nil {
				t.Fatal("marker ensure accepted non-legacy contract mismatch")
			}
		})
	}
}

func TestInsightJournalSchemaOfflineMigration(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	if _, err := db.pool.Exec(ctx, "DROP TABLE ai_insight_attempts"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.ensureInsightJournalSchema(context.Background()); err != nil {
			t.Errorf("restore journal: %v", err)
		}
	}()
	if err := db.EnsureSchemaContractContext(ctx); err == nil {
		t.Fatal("runtime accepted missing journal")
	}
	var missing bool
	if err := db.pool.QueryRow(ctx, "SELECT to_regclass(current_schema() || '.ai_insight_attempts') IS NULL").Scan(&missing); err != nil || !missing {
		t.Fatalf("runtime must leave journal installation to offline migration: missing=%v err=%v", missing, err)
	}
	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		t.Fatal(err)
	}
	run := uuid.New()
	const insert = `INSERT INTO ai_insight_attempts(id, run_id, number, started_at, date, lang, slot, outcome, reason, payload)
		VALUES ($1, $2, $3, NOW(), '2026-12-15', 'ru', 'overall', 'rejected', 'local_missing_day_fact', '{}')
		ON CONFLICT (run_id, number) DO NOTHING`
	for i, number := range []int{1, 2, 2} {
		if i == 2 {
			if err := db.MigrateSchemaContractContext(ctx); err != nil {
				t.Fatal(err)
			}
		}
		tag, err := db.pool.Exec(ctx, insert, uuid.New(), run, number)
		if err != nil || (tag.RowsAffected() == 1) != (i < 2) {
			t.Fatalf("insert %d: tag=%v err=%v", i, tag, err)
		}
	}
}

func TestGridSchemaOfflineMigration(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	tables := []string{"grid_hourly_measured", "grid_daily_measured", "grid_daily_baselines", "grid_hourly_composites", "grid_daily_composites", "grid_pending_settled"}
	if _, err := db.pool.Exec(ctx, "DROP TABLE "+strings.Join(tables, ", ")); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.ensureGridSchema(context.Background()); err != nil {
			t.Errorf("restore grid: %v", err)
		}
	}()
	if err := db.EnsureSchemaContractContext(ctx); err == nil {
		t.Fatal("runtime accepted missing grid tables")
	}
	var missing bool
	if err := db.pool.QueryRow(ctx, "SELECT to_regclass(current_schema() || '.grid_hourly_measured') IS NULL").Scan(&missing); err != nil || !missing {
		t.Fatalf("runtime must leave grid installation to offline migration: missing=%v err=%v", missing, err)
	}
	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO grid_pending_settled(date, layer, noted_at) VALUES ('2026-12-15', 'hourly', NOW()) ON CONFLICT (date, layer) DO NOTHING`
	for i := 0; i < 3; i++ {
		if i == 2 {
			if err := db.MigrateSchemaContractContext(ctx); err != nil {
				t.Fatal(err)
			}
		}
		tag, err := db.pool.Exec(ctx, insert)
		if err != nil || (tag.RowsAffected() == 1) != (i == 0) {
			t.Fatalf("insert %d: tag=%v err=%v", i, tag, err)
		}
	}
}
