package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"

	"errors"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

func TestRunValidatesFlags(t *testing.T) {
	for name, args := range map[string][]string{
		"no dsn":        {"--schema", "health"},
		"both targets":  {"--dsn", "postgres://x", "--schema", "health", "--all"},
		"no target":     {"--dsn", "postgres://x"},
		"bad schema":    {"--dsn", "postgres://x", "--schema", "a;b"},
		"bad limit":     {"--dsn", "postgres://x", "--schema", "health", "--list-limit", "0"},
		"positional":    {"--dsn", "postgres://x", "--schema", "health", "extra"},
		"bad flag name": {"--dsn", "postgres://x", "--schema", "health", "--assume-flags", "V2,BOGUS"},
		"bad as-of":     {"--dsn", "postgres://x", "--schema", "health", "--as-of", "yesterday"},
		"empty as-of":   {"--dsn", "postgres://x", "--schema", "health", "--as-of="},
	} {
		t.Setenv(dsnEnv, "")
		if _, err := run(context.Background(), args, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestParseAssumedFlags(t *testing.T) {
	flags, err := parseAssumedFlags("V2, SERVE")
	if err != nil || !flags.SleepV2 || !flags.Serve || flags.GoProjection {
		t.Fatalf("%+v %v", flags, err)
	}
	if none, err := parseAssumedFlags(""); err != nil || none != nil {
		t.Fatal("empty means unverified")
	}
}

// keywordDSN builds a libpq keyword DSN from the parsed test connection, so
// the fixtures work with URL DSNs, empty DSNs plus libpq environment, and sockets.
func keywordDSN(cfg *pgx.ConnConfig, database, user, password string) string {
	quote := func(v string) string {
		return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v) + "'"
	}
	parts := []string{"host=" + quote(cfg.Host), fmt.Sprintf("port=%d", cfg.Port), "dbname=" + quote(database), "user=" + quote(user)}
	if password != "" {
		parts = append(parts, "password="+quote(password))
	}
	if cfg.TLSConfig == nil && len(cfg.Fallbacks) == 0 {
		parts = append(parts, "sslmode=disable")
	}
	return strings.Join(parts, " ")
}

type scratchDB struct {
	dsn     string
	cfg     *pgx.ConnConfig
	pool    *pgxpool.Pool
	adminDB *pgxpool.Pool
	name    string
}

func newScratchDB(t *testing.T) *scratchDB {
	t.Helper()
	base := testdb.DSN(t)
	cfg, err := pgx.ParseConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, keywordDSN(cfg, cfg.Database, cfg.User, cfg.Password))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	name := strings.ReplaceAll("elig_"+uuid.NewString(), "-", "_")
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42501" {
			t.Skip("the test login cannot CREATE DATABASE")
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)") })
	dsn := keywordDSN(cfg, name, cfg.User, cfg.Password)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &scratchDB{dsn: dsn, cfg: cfg, pool: pool, adminDB: admin, name: name}
}

// tenant creates a schema with a valid identity marker for markerTenant.
func (s *scratchDB) tenant(t *testing.T, schema string, markerTenant uuid.UUID, settings map[string]string) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	pool, err := testdb.NewPool(ctx, s.dsn, schema)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := storage.NewFromPool(pool)
	if err := db.EnsureAllTables(); err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateSchemaContract(); err != nil {
		t.Fatal(err)
	}
	_, _ = pool.Exec(ctx, "DROP TABLE IF EXISTS __tenant_identity")
	if err := db.EnsureTenantIdentity(ctx, markerTenant, uuid.New()); err != nil {
		t.Fatal(err)
	}
	for key, value := range settings {
		if _, err := pool.Exec(ctx, `INSERT INTO settings(key,value) VALUES ($1,$2)`, key, value); err != nil {
			t.Fatal(err)
		}
	}
}

func (s *scratchDB) registry(t *testing.T) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `CREATE SCHEMA health_registry;
		CREATE TABLE health_registry.users(username text PRIMARY KEY, schema_name text UNIQUE NOT NULL,
			provisioning_state text NOT NULL, tenant_id uuid, db_isolation_ready boolean NOT NULL DEFAULT false,
			schema_contract_version integer, schema_contract_checksum text, created_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
}

func (s *scratchDB) register(t *testing.T, profile, schema, state string, tenant uuid.UUID, ready bool) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO health_registry.users
		(username,schema_name,provisioning_state,tenant_id,db_isolation_ready,schema_contract_version,schema_contract_checksum)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, profile, schema, state, tenant, ready, storage.SchemaContractVersion, storage.SchemaContractChecksum()); err != nil {
		t.Fatal(err)
	}
}

func TestRunReportsAllTenantsIdentityAndLimitedLogin(t *testing.T) {
	s := newScratchDB(t)
	ctx := context.Background()
	s.registry(t)
	first, second, imposter := uuid.New(), uuid.New(), uuid.New()
	s.tenant(t, "health", first, map[string]string{"sleep_rollout_mode": "off"})
	s.tenant(t, "health_second", second, nil)
	s.tenant(t, "health_swapped", uuid.New(), nil) // valid marker, but not the registry's tenant
	s.register(t, "admin", "health", "active", first, true)
	s.register(t, "second", "health_second", "active", second, false)
	s.register(t, "swapped", "health_swapped", "active", imposter, true)
	s.register(t, "gone", "health_gone", "disabled", uuid.New(), true)

	var out bytes.Buffer
	failed, err := run(ctx, []string{"--dsn", s.dsn, "--all", "--json"}, &out)
	if err != nil || !failed {
		t.Fatalf("a registry mismatch must fail the run: failed=%v err=%v", failed, err)
	}
	var reports []tenantReport
	if err := json.Unmarshal(out.Bytes(), &reports); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 3 {
		t.Fatalf("expected the three active tenants: %s", out.String())
	}
	if reports[0].Report == nil || reports[0].Report.Mode != "off" || reports[0].Report.DataReadiness.Path != "none" {
		t.Fatalf("admin: %s", out.String())
	}
	if reports[1].Report == nil || !strings.Contains(strings.Join(reports[1].Report.DataReadiness.Reasons, " "), "db_isolation_ready") {
		t.Fatalf("an active but isolation-unready row must be surfaced: %s", out.String())
	}
	if reports[2].Report != nil || !strings.Contains(reports[2].Error, "does not match the registry") {
		t.Fatalf("a marker of another tenant must be an error without a report: %+v", reports[2])
	}
	for _, secret := range []string{"password", s.cfg.Password, "postgres://"} {
		if secret != "" && strings.Contains(out.String(), secret) {
			t.Fatal("output contains a credential-like string")
		}
	}

	role := strings.ReplaceAll("elig_ro_"+uuid.NewString()[:8], "-", "_")
	const password = "elig-test-pw"
	for i, stmt := range []string{
		fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", role, password),
		fmt.Sprintf("GRANT USAGE ON SCHEMA health TO %s", role),
		fmt.Sprintf("GRANT SELECT ON ALL TABLES IN SCHEMA health TO %s", role),
	} {
		exec := s.pool.Exec
		if i == 0 {
			exec = s.adminDB.Exec
		}
		if _, err := exec(ctx, stmt); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "42501" {
				t.Skip("the test login cannot CREATE ROLE")
			}
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(), fmt.Sprintf("DROP OWNED BY %s", role))
		_, _ = s.adminDB.Exec(context.Background(), fmt.Sprintf("DROP ROLE IF EXISTS %s", role))
	})
	out.Reset()
	failed, err = run(ctx, []string{"--dsn", keywordDSN(s.cfg, s.name, role, password), "--schema", "health"}, &out)
	if err != nil || failed || !strings.Contains(out.String(), "data readiness: NONE") || !strings.Contains(out.String(), "rollout mode: off") ||
		!strings.Contains(out.String(), "switch eligibility: BLOCKED") {
		t.Fatalf("limited login: failed=%v err=%v out=%s", failed, err, out.String())
	}
}

func TestRunNeverPrintsStoredTextAndLabelsSimulation(t *testing.T) {
	s := newScratchDB(t)
	const sentinel = "SECRETSENTINEL"
	s.tenant(t, "health", uuid.New(), map[string]string{
		"sleep_rollout_mode":                sentinel,
		"sleep_rollout_preparation_window":  `{"from":"` + sentinel + `","through":"` + sentinel + `"}`,
		"sleep_go_projection":               `{"from":"` + sentinel + `","sources":["` + sentinel + `"]}`,
		"_cache_maintenance_v1":             `{"version":1,"` + sentinel + `":1}`,
		"sleep_rollout_publication":         `{"from":"` + sentinel + `"}`,
		"sleep_duration_comparison_enabled": sentinel,
	})
	for name, args := range map[string][]string{
		"text":      {"--dsn", s.dsn, "--schema", "health"},
		"json/full": {"--dsn", s.dsn, "--schema", "health", "--json", "--as-of", "2026-12-04T10:00:00Z", "--assume-flags", "V2,SERVE", "--evidence", "--full-audit"},
	} {
		var out bytes.Buffer
		if _, err := run(context.Background(), args, &out); err != nil {
			t.Fatalf("case %s failed", name) // the error text could echo arguments
		}
		if strings.Contains(out.String(), sentinel) {
			t.Fatalf("case %s: output leaked stored text", name)
		}
	}
	// Simulation label in text.
	s2 := newScratchDB(t)
	s2.tenant(t, "health", uuid.New(), map[string]string{"sleep_rollout_mode": "off"})
	var out bytes.Buffer
	if _, err := run(context.Background(), []string{"--dsn", s2.dsn, "--schema", "health", "--as-of", "2026-12-04T10:00:00Z"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "SIMULATION") {
		t.Fatalf("missing simulation label: %s", out.String())
	}
}

func TestRunZeroAsOfIsASimulation(t *testing.T) {
	s := newScratchDB(t)
	s.tenant(t, "health", uuid.New(), map[string]string{"sleep_rollout_mode": "off"})
	var out bytes.Buffer
	if _, err := run(context.Background(), []string{"--dsn", s.dsn, "--schema", "health", "--json",
		"--as-of", "0001-01-01T00:00:00Z", "--assume-flags", "V2,GO_PROJECTION,SERVE"}, &out); err != nil {
		t.Fatal("run failed")
	}
	var reports []tenantReport
	if err := json.Unmarshal(out.Bytes(), &reports); err != nil {
		t.Fatal(err)
	}
	r := reports[0].Report
	if !r.Simulation || r.SwitchEligibility.Status != storage.SleepSwitchSimulation {
		t.Fatalf("the zero instant must still be a simulation: %+v", r.SwitchEligibility)
	}
}

func TestRunUsesTheTenantTimezoneAcrossTheDateBoundary(t *testing.T) {
	s := newScratchDB(t)
	s.tenant(t, "health", uuid.New(), map[string]string{"sleep_rollout_mode": "off", "timezone": "Pacific/Auckland"})
	var out bytes.Buffer
	// 20:00 UTC on 2026-12-04 is already 2026-12-05 in Auckland (UTC+13).
	if _, err := run(context.Background(), []string{"--dsn", s.dsn, "--schema", "health", "--json", "--as-of", "2026-12-04T20:00:00Z"}, &out); err != nil {
		t.Fatal("run failed")
	}
	var reports []tenantReport
	if err := json.Unmarshal(out.Bytes(), &reports); err != nil {
		t.Fatal(err)
	}
	if got := reports[0].Report; got.Today != "2026-12-05" || got.Timezone != "Pacific/Auckland" {
		t.Fatalf("today=%s tz=%s", got.Today, got.Timezone)
	}
}

func TestRunRegistryLabelsAndMissingMarkerNeverReachTheOutput(t *testing.T) {
	s := newScratchDB(t)
	s.registry(t)
	good, empty := uuid.New(), uuid.New()
	s.tenant(t, "health", good, map[string]string{"sleep_rollout_mode": "off"})
	s.tenant(t, "health_empty", empty, map[string]string{"sleep_rollout_mode": "SECRETSENTINEL"})
	if _, err := s.pool.Exec(context.Background(), "DELETE FROM health_empty.__tenant_identity"); err != nil {
		t.Skip("marker table cannot be emptied in this server")
	}
	s.register(t, "evil\nprofile\x1b[31m", "health", "active", good, true)
	s.register(t, "plain", "bad\nschema;DROP", "active", uuid.New(), true)
	s.register(t, "unverified", "health_empty", "active", empty, true)
	for _, mode := range []string{"text", "json"} {
		args := []string{"--dsn", s.dsn, "--all"}
		if mode == "json" {
			args = append(args, "--json")
		}
		var out bytes.Buffer
		failed, err := run(context.Background(), args, &out)
		if err != nil || !failed {
			t.Fatalf("%s: a rejected tenant must fail the run", mode)
		}
		text := out.String()
		if mode == "text" && (strings.Contains(text, "\x1b") || strings.Contains(text, "evil\nprofile") || strings.Contains(text, "DROP")) {
			t.Fatal("registry label altered the text layout")
		}
		if strings.Contains(text, "DROP") || strings.Contains(text, "SECRETSENTINEL") || strings.Contains(text, "evil") {
			t.Fatalf("%s: raw registry or schema text reached the output", mode)
		}
		if !strings.Contains(text, "(invalid schema name)") || !strings.Contains(text, "could not be established") {
			t.Fatalf("%s: missing placeholders or the identity error", mode)
		}
	}
}

func TestRunDoesNotLogDatabaseErrors(t *testing.T) {
	s := newScratchDB(t)
	ctx := context.Background()
	s.tenant(t, "health", uuid.New(), map[string]string{"sleep_rollout_mode": "off"})
	role := strings.ReplaceAll("elig_nosel_"+uuid.NewString()[:8], "-", "_")
	if _, err := s.adminDB.Exec(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD 'pw'", role)); err != nil {
		t.Skip("the test login cannot CREATE ROLE")
	}
	t.Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(), fmt.Sprintf("DROP OWNED BY %s", role))
		_, _ = s.adminDB.Exec(context.Background(), fmt.Sprintf("DROP ROLE IF EXISTS %s", role))
	})
	if _, err := s.pool.Exec(ctx, fmt.Sprintf("GRANT USAGE ON SCHEMA health TO %s", role)); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	var out bytes.Buffer
	failed, err := run(ctx, []string{"--dsn", keywordDSN(s.cfg, s.name, role, "pw"), "--schema", "health"}, &out)
	if err != nil || !failed || !strings.Contains(out.String(), "SQLSTATE 42501") {
		t.Fatalf("expected a sanitized permission error entry (failed=%v): %s", failed, strings.ReplaceAll(out.String(), "pw", "***"))
	}
	if logged.Len() != 0 {
		t.Fatal("the run wrote to the log")
	}
}
