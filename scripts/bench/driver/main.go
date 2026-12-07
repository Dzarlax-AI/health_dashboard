// Command driver is the Go half of scripts/bench/full-recompute.sh. It only
// calls production code paths (tenant provisioning, the XML ImportSession and
// RunCacheMaintenance); it adds no behaviour to them.
//
//	driver provision --username U --schema S --tz TZ --dsn-out FILE   (env: BENCH_ADMIN_DSN, BENCH_REGISTRY_DSN, BENCH_TENANT_BASE, BENCH_MASTER_SECRET)
//	driver import    --dsn-file FILE --schema S --xml FILE
//	driver maintain  --dsn-file FILE --schema S
//	driver identity   (prints storage.CacheMaintenanceIdentity())
//
// provision creates an isolated tenant (UUID-derived login, schema ownership,
// ACLs, __tenant_identity marker) through tenants.AdminProvisioner, enrolls it
// in the dbt worker (hdbt_state.shadow_enabled) and enables decision capture
// and decision-result reads. The tenant DSN is written to --dsn-out (mode 0400).
//
// maintain runs storage.RunCacheMaintenance the way the server's startup
// refresh does, and prints the cache_maintenance_phase / cache_maintenance_run
// log lines (stderr) plus one JSON summary line on stdout.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"health-receiver/internal/applehealth"
	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: driver provision|import|maintain [flags]")
	}
	cmd, args := os.Args[1], os.Args[2:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	username := fs.String("username", "bench", "provision: registry username")
	schema := fs.String("schema", "", "tenant schema")
	tz := fs.String("tz", "Europe/Belgrade", "provision: tenant timezone")
	dsnOut := fs.String("dsn-out", "", "provision: write the tenant DSN here (mode 0400)")
	dsnFile := fs.String("dsn-file", "", "import/maintain: tenant DSN file")
	xmlPath := fs.String("xml", "", "import: Apple Health export.xml")
	_ = fs.Parse(args)
	ctx := context.Background()
	var err error
	switch cmd {
	case "provision":
		err = provision(ctx, *username, *schema, *tz, *dsnOut)
	case "import":
		err = importXML(ctx, *dsnFile, *schema, *xmlPath)
	case "maintain":
		err = maintain(ctx, *dsnFile, *schema)
	case "identity":
		fmt.Println(storage.CacheMaintenanceIdentity())
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		log.Fatalf("%s: %v", cmd, err)
	}
}

func provision(ctx context.Context, username, schema, tz, dsnOut string) error {
	if schema == "" || !filepath.IsAbs(dsnOut) {
		return fmt.Errorf("--schema and an absolute --dsn-out are required")
	}
	admin, regDSN, base, secret := os.Getenv("BENCH_ADMIN_DSN"), os.Getenv("BENCH_REGISTRY_DSN"), os.Getenv("BENCH_TENANT_BASE"), os.Getenv("BENCH_MASTER_SECRET")
	if admin == "" || regDSN == "" || base == "" || len(secret) < 32 {
		return fmt.Errorf("BENCH_ADMIN_DSN, BENCH_REGISTRY_DSN, BENCH_TENANT_BASE and a 32+ byte BENCH_MASTER_SECRET are required")
	}
	deriver := tenants.CredentialDeriver{Current: tenants.SecretVersion{Version: 1, Secret: []byte(secret)}}
	reg, err := registry.New(ctx, regDSN)
	if err != nil {
		return err
	}
	defer reg.Close()
	if err := reg.EnsureSchema(ctx); err != nil {
		return err
	}
	prov, err := tenants.NewProvisioner(ctx, admin, base, deriver, reg)
	if err != nil {
		return err
	}
	defer prov.Close()
	started := time.Now()
	user, err := prov.CreateFirstTenant(ctx, registry.CreateUserReq{Username: username, SchemaName: schema, Password: "bench-not-a-secret-" + username, IsAdmin: true})
	if err != nil {
		return err
	}
	password, err := deriver.Derive(user.TenantID, user.DBRole, user.DBCredentialVersion)
	if err != nil {
		return err
	}
	u, err := url.Parse(base)
	if err != nil {
		return err
	}
	u.User = url.UserPassword(user.DBRole, password)
	if err := os.WriteFile(dsnOut, []byte(u.String()+"\n"), 0o400); err != nil {
		return err
	}
	db, err := openTenant(ctx, dsnOut, schema)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.AssertIdentity(ctx, user.DBRole, schema); err != nil {
		return err
	}
	if err := db.SaveSettings(map[string]string{
		"timezone":                         tz,
		storage.SettingDecisionCapture:     "true",
		storage.SettingDecisionResultReads: "true",
	}); err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `SET search_path TO `+pgx.Identifier{schema}.Sanitize()+`; UPDATE hdbt_state SET shadow_enabled=true WHERE singleton`); err != nil {
		return fmt.Errorf("enroll dbt worker: %w", err)
	}
	out, _ := json.Marshal(map[string]any{"tenant_id": user.TenantID.String(), "schema": schema, "role": user.DBRole, "provision_seconds": time.Since(started).Seconds()})
	fmt.Println(string(out))
	return nil
}

func openTenant(ctx context.Context, dsnFile, schema string) (*storage.DB, error) {
	raw, err := os.ReadFile(dsnFile)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimSpace(string(raw)))
	if err != nil || u.User == nil {
		return nil, fmt.Errorf("bad DSN file")
	}
	password, _ := u.User.Password()
	role := u.User.Username()
	u.User = nil
	return storage.NewRestrictedTenant(ctx, u.String(), role, password, schema)
}

// importXML stages the export through the real ImportSession (the path of
// cmd/import and the Admin UI). Unlike cmd/import it does not run the legacy
// force backfill: the maintenance run under test builds the caches.
func importXML(ctx context.Context, dsnFile, schema, xmlPath string) error {
	db, err := openTenant(ctx, dsnFile, schema)
	if err != nil {
		return err
	}
	defer db.Close()
	snapshotAt, found, err := applehealth.ExportDateFromXMLFile(xmlPath)
	if err != nil || !found {
		log.Printf("export date unavailable (found=%v err=%v): importing without a snapshot clock", found, err)
	}
	session, err := db.BeginAppleHealthXMLImport(storage.ImportOptions{
		SourceName: "apple-health-bench-import", SnapshotAt: snapshotAt, UnverifiedCoverage: true, CatalogNormalized: true,
	})
	if err != nil {
		return err
	}
	started := time.Now()
	var points, workouts int
	var pendingPts []storage.MetricPoint
	var stageErr error
	flush := func() {
		if len(pendingPts) == 0 || stageErr != nil {
			return
		}
		points += len(pendingPts)
		stageErr = session.AddPoints(pendingPts)
		pendingPts = pendingPts[:0]
	}
	opts := applehealth.EmitOptions{
		Points: func(p []storage.MetricPoint) {
			pendingPts = append(pendingPts, p...)
			if len(pendingPts) >= 100000 {
				flush()
			}
		},
		Workouts: func(w []storage.Workout) {
			workouts += len(w)
			if stageErr == nil {
				stageErr = session.AddWorkouts(w)
			}
		},
	}
	parseErr := applehealth.ParseXMLFileWithOptions(xmlPath, opts, nil)
	flush()
	if parseErr != nil || stageErr != nil {
		err := parseErr
		if err == nil {
			err = stageErr
		}
		session.Abort(err)
		return err
	}
	counters, err := session.Commit()
	if err != nil {
		return err
	}
	out, _ := json.Marshal(map[string]any{"parsed_points": counters.ParsedPoints, "inserted_points": counters.InsertedPoints,
		"workouts": workouts, "seconds": time.Since(started).Seconds()})
	fmt.Println(string(out))
	return nil
}

func maintain(ctx context.Context, dsnFile, schema string) error {
	db, err := openTenant(ctx, dsnFile, schema)
	if err != nil {
		return err
	}
	defer db.Close()
	tz, err := db.GetSettingStrict("timezone")
	if err != nil || tz == "" {
		return fmt.Errorf("tenant timezone setting: %q %v", tz, err)
	}
	started := time.Now()
	// Same call as startup maintenance. The server's finish callback wakes the
	// Today coordinator; the bench has no coordinator and no concurrent sync,
	// so the durable dirty journal must already be empty.
	err = db.RunCacheMaintenance(ctx, tz, func([]string) error { return nil })
	out, _ := json.Marshal(map[string]any{"identity": storage.CacheMaintenanceIdentity(), "seconds": time.Since(started).Seconds(), "ok": err == nil})
	fmt.Println(string(out))
	return err
}
