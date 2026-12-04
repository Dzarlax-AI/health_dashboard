package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

func TestRunValidatesFlags(t *testing.T) {
	clock := time.Now
	for name, args := range map[string][]string{
		"no dsn":       {"--schema", "health"},
		"both targets": {"--dsn", "postgres://x", "--schema", "health", "--all"},
		"no target":    {"--dsn", "postgres://x"},
		"bad schema":   {"--dsn", "postgres://x", "--schema", "a;b"},
		"bad limit":    {"--dsn", "postgres://x", "--schema", "health", "--list-limit", "0"},
		"positional":   {"--dsn", "postgres://x", "--schema", "health", "extra"},
	} {
		t.Setenv(dsnEnv, "")
		if _, err := run(context.Background(), args, &bytes.Buffer{}, clock); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// Builds a scratch database with a registry and two tenant schemas, then runs
// the command through an admin DSN (--all) and a limited, read-only login.
func TestRunReportsAllTenantsAndLimitedLogin(t *testing.T) {
	base := testdb.DSN(t)
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := strings.ReplaceAll("elig_"+uuid.NewString(), "-", "_")
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)") }()
	u, err := url.Parse(base)
	if err != nil {
		t.Skip("DSN is not a URL")
	}
	u.Path = "/" + name
	dsn := u.String()

	scratch, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer scratch.Close()
	if _, err := scratch.Exec(ctx, `CREATE SCHEMA health_registry;
		CREATE TABLE health_registry.users(username text PRIMARY KEY, schema_name text UNIQUE NOT NULL,
			provisioning_state text NOT NULL, created_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	for i, schema := range []string{"health", "health_second"} {
		if _, err := scratch.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
			t.Fatal(err)
		}
		pool, err := testdb.NewPool(ctx, dsn, schema)
		if err != nil {
			t.Fatal(err)
		}
		db := storage.NewFromPool(pool)
		if err := db.EnsureAllTables(); err != nil {
			t.Fatal(err)
		}
		if err := db.MigrateSchemaContract(); err != nil {
			t.Fatal(err)
		}
		_, _ = pool.Exec(ctx, "DROP TABLE IF EXISTS __tenant_identity")
		if err := db.EnsureTenantIdentity(ctx, uuid.New(), uuid.New()); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, err := pool.Exec(ctx, `INSERT INTO settings(key,value) VALUES ('sleep_rollout_mode','off')`); err != nil {
				t.Fatal(err)
			}
		}
		db.Close()
		if _, err := scratch.Exec(ctx, `INSERT INTO health_registry.users(username,schema_name,provisioning_state) VALUES ($1,$2,'active')`,
			map[int]string{0: "admin", 1: "second"}[i], schema); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := scratch.Exec(ctx, `INSERT INTO health_registry.users(username,schema_name,provisioning_state) VALUES ('gone','health_gone','disabled')`); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	failed, err := run(ctx, []string{"--dsn", dsn, "--all", "--json"}, &out, time.Now)
	if err != nil || failed {
		t.Fatalf("failed=%v err=%v out=%s", failed, err, out.String())
	}
	var reports []tenantReport
	if err := json.Unmarshal(out.Bytes(), &reports); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 2 || reports[0].Profile != "admin" || reports[0].Report.Mode != "off" ||
		reports[1].Report.Mode != "unset" || reports[0].Report.Decision.Path != "none" {
		t.Fatalf("unexpected reports: %s", out.String())
	}
	if strings.Contains(out.String(), "postgres://") {
		t.Fatal("output must not contain the DSN")
	}

	role := strings.ReplaceAll("elig_ro_"+uuid.NewString()[:8], "-", "_")
	for _, stmt := range []string{
		fmt.Sprintf("CREATE ROLE %s LOGIN", role),
		fmt.Sprintf("GRANT USAGE ON SCHEMA health TO %s", role),
		fmt.Sprintf("GRANT SELECT ON ALL TABLES IN SCHEMA health TO %s", role),
	} {
		if _, err := scratch.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		_, _ = scratch.Exec(context.Background(), fmt.Sprintf("DROP OWNED BY %s", role))
		_, _ = admin.Exec(context.Background(), fmt.Sprintf("DROP ROLE IF EXISTS %s", role))
	}()
	u.User = url.User(role)
	out.Reset()
	failed, err = run(ctx, []string{"--dsn", u.String(), "--schema", "health"}, &out, time.Now)
	if err != nil || failed || !strings.Contains(out.String(), "decision: NONE") || !strings.Contains(out.String(), "rollout mode: off") {
		t.Fatalf("limited login: failed=%v err=%v out=%s", failed, err, out.String())
	}
}
