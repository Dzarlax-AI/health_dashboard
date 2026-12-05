package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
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

// runCLI runs the command and returns everything it printed to stdout.
func runCLI(t *testing.T, args ...string) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdout
	os.Stdout = writer
	runErr := run(args, time.Now)
	os.Stdout = original
	writer.Close()
	out, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if runErr != nil {
		t.Fatalf("sleep_shadow %v: %v", args, runErr)
	}
	return string(out)
}

func topLevelKeys(t *testing.T, raw string) []string {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &object); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// The production command must switch through SwitchRollout and print its
// RolloutPublication, with no conversion back to the old sleep type.
func TestSwitchServerModePrintsRolloutPublication(t *testing.T) {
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
	name := pgx.Identifier{testdb.SchemaName("sleep_switch_cli")}.Sanitize()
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

	const schema = "switch_cli"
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
	// Cleanups run last-in first-out: the restricted pool is closed before this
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
	from, through := today.AddDate(0, 0, -2).Format(time.DateOnly), today.Format(time.DateOnly)
	if _, err := root.Exec(ctx, `INSERT INTO `+schema+`.settings(key,value) VALUES ($1,'prepare')`, storage.SleepRolloutModeSetting); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Exec(ctx, `INSERT INTO `+schema+`.sleep_rollout_daily(wake_date,generation,candidate,revision,sleep_seconds)
		SELECT d::date,1,'["watch","n"]',1,25200 FROM generate_series($1::date,$2::date,interval '1 day') d`, from, through); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RebuildSleepRolloutPreparation(ctx, id, from, through); err != nil {
		t.Fatal(err)
	}

	t.Setenv("SLEEP_SHADOW_DATABASE_URL", fmt.Sprintf("host=%s port=%d dbname=%s user=%s password=%s sslmode=disable",
		cfg.ConnConfig.Host, cfg.ConnConfig.Port, cfg.ConnConfig.Database, role, password))
	t.Setenv("SLEEP_SHADOW_READINESS_SCHEMA", "")
	t.Setenv("SLEEP_SHADOW_READINESS_PROFILE", "")
	common := []string{"-audit-server-schema", schema, "-audit-server-tenant", id.String(),
		"-audit-server-from", from, "-audit-server-through", through}
	evidenceOf := func() string {
		t.Helper()
		var report struct {
			Evidence string `json:"evidence"`
		}
		if err := json.Unmarshal([]byte(runCLI(t, common...)), &report); err != nil || report.Evidence == "" {
			t.Fatalf("audit evidence %q: %v", report.Evidence, err)
		}
		return report.Evidence
	}
	wantKeys := []string{"active", "boundary", "evidence", "from", "node", "tenant", "through"}

	served := runCLI(t, append(slices.Clone(common), "-switch-server-mode", "serve", "-switch-server-evidence", evidenceOf())...)
	if got := topLevelKeys(t, served); !slices.Equal(got, wantKeys) {
		t.Fatalf("serve printed keys %v, want %v: %s", got, wantKeys, served)
	}
	var publication storage.RolloutPublication
	if err := json.Unmarshal([]byte(served), &publication); err != nil || publication.Node != storage.RolloutNodeSleep ||
		!publication.Active || publication.Tenant != id || publication.From != from || publication.Through != through {
		t.Fatalf("serve printed %+v %v", publication, err)
	}
	var transition string
	if err := root.QueryRow(ctx, `SELECT value FROM `+schema+`.settings WHERE key='rollout_transition_v1:sleep'`).Scan(&transition); err != nil ||
		!strings.Contains(transition, `"from":"prepare"`) || !strings.Contains(transition, `"to":"serve"`) {
		t.Fatalf("recorded transition %q: %v", transition, err)
	}

	off := runCLI(t, append(slices.Clone(common), "-switch-server-mode", "off", "-switch-server-evidence", evidenceOf())...)
	if got := topLevelKeys(t, off); !slices.Equal(got, wantKeys) {
		t.Fatalf("off printed keys %v: %s", got, off)
	}
}
