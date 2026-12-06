package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
	"health-receiver/internal/testdb"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), args, &stdout, &stderr, func() time.Time {
		return time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("x", 3600))
	})
	return code, stdout.String(), stderr.String()
}

func TestUnknownNodeListsKnownNodes(t *testing.T) {
	code, _, stderr := runCLI(t, "audit", "-node", "readiness", "-schema", "s", "-tenant", uuid.NewString(), "-from", "2026-01-01", "-through", "2026-01-02")
	if code != exitUsage || !strings.Contains(stderr, `unknown node "readiness"`) || !strings.Contains(stderr, "known nodes: sleep") {
		t.Fatalf("%d %q", code, stderr)
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"nope"},
		{"audit", "-node", "sleep"},
		{"switch", "-node", "sleep", "-schema", "s", "-tenant", "t", "-from", "a", "-through", "b", "-evidence", "e", "-mode", "prepare"},
		{"switch", "-node", "sleep", "-schema", "s", "-tenant", "t", "-from", "a", "-through", "b", "-mode", "serve"},
	} {
		if code, _, stderr := runCLI(t, args...); code != exitUsage || stderr == "" {
			t.Fatalf("%v: %d %q", args, code, stderr)
		}
	}
}

func TestEvidenceFromAuditFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.json")
	if err := os.WriteFile(path, []byte(`{"as_of":"x","evidence":"abc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveEvidence("@" + path); err != nil || got != "abc" {
		t.Fatalf("%q %v", got, err)
	}
	if got, err := resolveEvidence("plain"); err != nil || got != "plain" {
		t.Fatalf("%q %v", got, err)
	}
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveEvidence("@" + path); err == nil {
		t.Fatal("an audit file without evidence must be refused")
	}
}

type cliFixture struct {
	root       *pgxpool.Pool
	db         *storage.DB
	schema     string
	tenant     uuid.UUID
	from       string
	through    string
	base, user string
}

// newCLIFixture creates a disposable database with one restricted tenant
// role that owns a migrated schema holding a legacy sleep window.
func newCLIFixture(t *testing.T) *cliFixture {
	t.Helper()
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(testdb.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(config.ConnConfig.Host) || len(config.ConnConfig.Fallbacks) != 0 {
		t.Skip("the restricted tenant command needs a disposable local Unix socket")
	}
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "")
	t.Setenv("REPORT_TZ", "UTC")

	admin, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	name := pgx.Identifier{testdb.SchemaName("rollout_audit_cli")}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	cfg := config.Copy()
	cfg.ConnConfig.Database = strings.Trim(name, "\"")
	root, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(root.Close)

	const schema = "audit_cli"
	id := uuid.New()
	role := tenants.TenantRoleName(id)
	deriver := tenants.CredentialDeriver{Current: tenants.SecretVersion{Version: 1, Secret: []byte("synthetic-rollout-fixture-32-byte-secret")}}
	password, err := deriver.Derive(id, role, 1)
	if err != nil {
		t.Fatal(err)
	}
	roleSQL := pgx.Identifier{role}.Sanitize()
	for _, statement := range []string{
		"CREATE ROLE " + roleSQL + " LOGIN PASSWORD '" + strings.ReplaceAll(password, "'", "''") + "'",
		"CREATE SCHEMA " + pgx.Identifier{schema}.Sanitize() + " AUTHORIZATION " + roleSQL,
	} {
		if _, err := root.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	// Cleanups run last-in first-out: the restricted pool closes before this
	// runs, and root closes after it. The role owns the schema, so its objects
	// go first.
	t.Cleanup(func() {
		if _, err := root.Exec(context.Background(), "DROP OWNED BY "+roleSQL); err != nil {
			t.Error(err)
		}
		if _, err := admin.Exec(context.Background(), "DROP ROLE "+roleSQL); err != nil {
			t.Error(err)
		}
	})
	base := fmt.Sprintf("host=%s port=%d dbname=%s sslmode=disable", cfg.ConnConfig.Host, cfg.ConnConfig.Port, cfg.ConnConfig.Database)
	db, err := storage.NewRestrictedTenant(ctx, base, role, password, schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.MigrateSchemaContract(); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureTenantIdentity(ctx, id, uuid.New()); err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	f := &cliFixture{root: root, db: db, schema: schema, tenant: id,
		from: today.AddDate(0, 0, -2).Format(time.DateOnly), through: today.Format(time.DateOnly)}
	if _, err := root.Exec(ctx, `INSERT INTO `+schema+`.settings(key,value) VALUES ($1,'prepare')`, storage.SleepRolloutModeSetting); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Exec(ctx, `INSERT INTO `+schema+`.sleep_rollout_daily(wake_date,generation,candidate,revision,sleep_seconds)
		SELECT d::date,1,'["watch","n"]',1,25200 FROM generate_series($1::date,$2::date,interval '1 day') d`, f.from, f.through); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROLLOUT_AUDIT_DATABASE_URL", fmt.Sprintf("host=%s port=%d dbname=%s user=%s password=%s sslmode=disable",
		cfg.ConnConfig.Host, cfg.ConnConfig.Port, cfg.ConnConfig.Database, role, password))
	return f
}

func (f *cliFixture) common(command string) []string {
	return []string{command, "-node", "sleep", "-schema", f.schema, "-tenant", f.tenant.String(), "-from", f.from, "-through", f.through}
}

func (f *cliFixture) setting(t *testing.T, key string) string {
	t.Helper()
	var value string
	err := f.root.QueryRow(context.Background(), `SELECT value FROM `+f.schema+`.settings WHERE key=$1`, key).Scan(&value)
	if err == pgx.ErrNoRows {
		return "<absent>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestAuditAndSwitchExitCodes(t *testing.T) {
	ctx := context.Background()
	f := newCLIFixture(t)

	// Owned dates without prepared results are not ready: exit 3, report written.
	out := filepath.Join(t.TempDir(), "audit.json")
	code, stdout, stderr := runCLI(t, append(f.common("audit"), "-out", out)...)
	if code != exitNotReady || stdout != "" {
		t.Fatalf("not ready: code %d stdout %q stderr %q", code, stdout, stderr)
	}
	var notReady struct {
		AsOf     string `json:"as_of"`
		Ready    bool   `json:"ready"`
		Evidence string `json:"evidence"`
		Diff     *struct {
			Mismatched     int `json:"mismatched"`
			FirstDiverging *struct {
				Key   string `json:"key"`
				Field string `json:"field"`
			} `json:"first_diverging"`
		} `json:"diff"`
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &notReady); err != nil || notReady.Ready || notReady.Evidence == "" ||
		notReady.AsOf != "2026-01-02T02:04:05Z" || notReady.Diff == nil || notReady.Diff.Mismatched != 3 ||
		notReady.Diff.FirstDiverging == nil || notReady.Diff.FirstDiverging.Key != f.from || notReady.Diff.FirstDiverging.Field != "result" {
		t.Fatalf("report %s: %v", raw, err)
	}

	if _, err := f.db.RebuildSleepRolloutPreparation(ctx, f.tenant, f.from, f.through); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runCLI(t, f.common("audit")...)
	if code != exitOK {
		t.Fatalf("ready: code %d stderr %q", code, stderr)
	}
	var ready storage.RolloutAudit
	if err := json.Unmarshal([]byte(stdout), &ready); err != nil || !ready.Ready || ready.Diff == nil || !ready.Diff.Equal() || ready.Diff.Matched != 3 {
		t.Fatalf("%s %v", stdout, err)
	}

	// A change after the audit blocks the switch and leaves the settings alone.
	before := []string{f.setting(t, storage.SleepRolloutModeSetting), f.setting(t, "rollout_transition_v1:sleep")}
	if _, err := f.root.Exec(ctx, `UPDATE `+f.schema+`.sleep_rollout_daily SET sleep_seconds=sleep_seconds WHERE wake_date=$1::date`, f.from); err != nil {
		t.Fatal(err)
	}
	switchArgs := append(f.common("switch"), "-mode", "serve", "-evidence", ready.Evidence)
	code, stdout, stderr = runCLI(t, switchArgs...)
	if code != exitError || stdout != "" || !strings.Contains(stderr, storage.ErrSleepRolloutEvidenceChanged.Error()) {
		t.Fatalf("stale evidence: code %d stdout %q stderr %q", code, stdout, stderr)
	}
	after := []string{f.setting(t, storage.SleepRolloutModeSetting), f.setting(t, "rollout_transition_v1:sleep")}
	if after[0] != before[0] || after[1] != before[1] || after[1] != "<absent>" {
		t.Fatalf("settings changed: %v -> %v", before, after)
	}

	// Fresh evidence through the file form switches.
	fresh := filepath.Join(t.TempDir(), "fresh.json")
	if code, _, stderr := runCLI(t, append(f.common("audit"), "-out", fresh)...); code != exitOK {
		t.Fatalf("fresh audit: %d %q", code, stderr)
	}
	code, stdout, stderr = runCLI(t, append(f.common("switch"), "-mode", "serve", "-evidence", "@"+fresh)...)
	if code != exitOK {
		t.Fatalf("switch: code %d stderr %q", code, stderr)
	}
	var publication storage.RolloutPublication
	if err := json.Unmarshal([]byte(stdout), &publication); err != nil || !publication.Active || publication.Tenant != f.tenant {
		t.Fatalf("%s %v", stdout, err)
	}
	if got := f.setting(t, "rollout_transition_v1:sleep"); !strings.Contains(got, `"to":"serve"`) {
		t.Fatalf("transition %q", got)
	}
}

func TestWrongTenantLoginIsRefused(t *testing.T) {
	f := newCLIFixture(t)
	args := f.common("audit")
	for i, a := range args {
		if a == f.tenant.String() {
			args[i] = uuid.NewString()
		}
	}
	if code, _, stderr := runCLI(t, args...); code != exitError || !strings.Contains(stderr, "expected tenant's PostgreSQL login") {
		t.Fatalf("%d %q", code, stderr)
	}
}

func TestOrdinaryReadsUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"ordinary-reads", "-node", "sleep", "-schema", "s"},
		{"ordinary-reads", "-node", "sleep", "-schema", "s", "-tenant", "t", "-from", "2026-01-01"},
		{"ordinary-reads", "-node", "sleep", "-schema", "s", "-tenant", "t", "-evidence", "e", "-out", "x"},
	} {
		if code, _, stderr := runCLI(t, args...); code != exitUsage || stderr == "" {
			t.Fatalf("%v: %d %q", args, code, stderr)
		}
	}
}

func TestOrdinaryReadsPlanThenApply(t *testing.T) {
	ctx := context.Background()
	f := newCLIFixture(t)
	projection := fmt.Sprintf(`{"from":%q,"through":%q,"sources":["watch"]}`, f.from, f.through)
	if _, err := f.root.Exec(ctx, `INSERT INTO `+f.schema+`.settings(key,value) VALUES ($1,$2)`, storage.SleepGoProjectionSetting, projection); err != nil {
		t.Fatal(err)
	}
	common := []string{"ordinary-reads", "-node", "sleep", "-schema", f.schema, "-tenant", f.tenant.String()}

	plan := filepath.Join(t.TempDir(), "plan.json")
	if code, stdout, stderr := runCLI(t, append(common, "-out", plan)...); code != exitOK || stdout != "" {
		t.Fatalf("plan: %d %q %q", code, stdout, stderr)
	}
	var planned storage.RolloutOrdinaryReads
	raw, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &planned); err != nil || planned.Applied || planned.Evidence == "" ||
		len(planned.Changes) != 1 || planned.Changes[0] != storage.OrdinaryReadsDeletePreparedProjection {
		t.Fatalf("plan %s %v", raw, err)
	}
	if got := f.setting(t, storage.SleepGoProjectionSetting); got != projection {
		t.Fatalf("planning wrote settings: %q", got)
	}

	code, stdout, stderr := runCLI(t, append(common, "-evidence", "@"+plan)...)
	var applied storage.RolloutOrdinaryReads
	if code != exitOK || json.Unmarshal([]byte(stdout), &applied) != nil || !applied.Applied {
		t.Fatalf("apply: %d %q %q", code, stdout, stderr)
	}
	if got := f.setting(t, storage.SleepGoProjectionSetting); got != "<absent>" {
		t.Fatalf("prepared projection kept: %q", got)
	}
	if got := f.setting(t, "rollout_transition_v1:sleep"); !strings.Contains(got, `"kind":"ordinary_reads"`) {
		t.Fatalf("transition %q", got)
	}
	// The applied plan is spent: its evidence no longer matches.
	if code, _, stderr := runCLI(t, append(common, "-evidence", "@"+plan)...); code != exitError ||
		!strings.Contains(stderr, storage.ErrSleepRolloutEvidenceChanged.Error()) {
		t.Fatalf("spent plan: %d %q", code, stderr)
	}
}

func TestTraceWithoutPublicationIsOrdinary(t *testing.T) {
	f := newCLIFixture(t)
	code, stdout, stderr := runCLI(t, "trace", "-node", "sleep", "-schema", f.schema, "-tenant", f.tenant.String(), "-days", "3")
	var report storage.SleepServingTraceReport
	if code != exitOK || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Reads) != 3 || report.Days != 3 {
		t.Fatalf("%d %q %q", code, stdout, stderr)
	}
	for _, read := range report.Reads {
		if read.Handled || read.Path != storage.ServingPathLegacy {
			t.Fatalf("%+v", read)
		}
	}
	if code, _, _ := runCLI(t, "trace", "-node", "sleep", "-schema", f.schema, "-tenant", f.tenant.String(), "-days", "0"); code != exitUsage {
		t.Fatalf("days 0: %d", code)
	}
}
