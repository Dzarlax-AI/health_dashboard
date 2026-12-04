// Command dedup_instant removes metric_points rows that repeat a stored
// observation under another nonzero UTC-offset rendering (Apple Health
// export.xml imported in two DST seasons before schema contract v26).
//
// It defaults to a read-only dry-run report and requires --apply to delete.
// See docs/INSTANT_DEDUP.md for the operator runbook.
//
//	DATABASE_URL=postgres://... go run ./cmd/dedup_instant --schema health
//	DATABASE_URL=postgres://... go run ./cmd/dedup_instant --schema health \
//	    --apply --from 2026-01-01 --to 2026-03-31 --backup-table metric_points_instant_dedup_backup
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

type metricList []string

func (m *metricList) String() string { return strings.Join(*m, ",") }

func (m *metricList) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*m = append(*m, part)
		}
	}
	return nil
}

func main() {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		log.Fatal("DATABASE_URL environment variable is required")
	}
	var metrics metricList
	schema := flag.String("schema", "", "Tenant schema; empty uses DATABASE_URL search_path")
	apply := flag.Bool("apply", false, "Delete duplicate renderings; default is a read-only dry-run")
	from := flag.String("from", "", "First UTC date (YYYY-MM-DD) of the observation instant; default earliest")
	to := flag.String("to", "", "Last UTC date (YYYY-MM-DD) of the observation instant, inclusive; default latest")
	flag.Var(&metrics, "metric", "Metric name to process (repeatable or comma-separated); default all")
	batchDays := flag.Int("batch-days", 1, "UTC days per window/transaction")
	limitDays := flag.Int("limit-days", 0, "Stop after this many windows containing duplicates (staged rollout); 0 = no limit")
	backupTable := flag.String("backup-table", "", "Required with --apply: copy deleted rows (and refreshed survivors' previous state) into this tenant table first")
	noBackup := flag.Bool("no-backup", false, "With --apply: explicitly run without --backup-table (provenance of deleted renderings is then lost)")
	sampleDays := flag.Int("sample-days", 5, "Before/after daily totals reported per metric")
	examples := flag.Int("examples", 20, "Example groups that are kept (value conflicts, ineligible)")
	batchTimeout := flag.Duration("batch-timeout", 2*time.Minute, "Deadline for one window transaction")
	quiet := flag.Bool("quiet", false, "Do not log each window that contains duplicates")
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatalf("unexpected arguments: %v", flag.Args())
	}
	if *backupTable != "" && !*apply {
		log.Fatal("--backup-table requires --apply")
	}
	// The backup keeps the history of which rendering, receipt and import run
	// each deleted row came from and which survivor replaced it. Losing that
	// must be a deliberate choice, not a forgotten flag.
	if *apply && *backupTable == "" && !*noBackup {
		log.Fatal("--apply requires --backup-table (or an explicit --no-backup)")
	}
	if *noBackup && *backupTable != "" {
		log.Fatal("--no-backup and --backup-table are mutually exclusive")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := openTenantDB(ctx, dbURL, *schema)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()

	opts := storage.InstantDedupOptions{
		From: *from, To: *to, Metrics: metrics, Apply: *apply,
		BatchDays: *batchDays, LimitDays: *limitDays, BackupTable: *backupTable,
		SampleDays: *sampleDays, ExampleLimit: *examples, BatchTimeout: *batchTimeout,
	}
	if !*quiet {
		opts.Progress = func(w storage.InstantDedupWindow) {
			verb := "would delete"
			if w.Applied {
				verb = "deleted"
			}
			log.Printf("window %s..%s groups=%d %s=%d skipped_groups=%d refreshed=%d dirty_dates=%d (%s)",
				w.From, w.To, w.CollapseGroups, verb, w.RowsDeleted, w.SkippedGroups, w.SurvivorsRefreshed,
				len(w.DirtyDates), w.Elapsed.Round(time.Millisecond))
		}
	}
	report, err := db.DedupInstantRenderings(ctx, opts)
	if report != nil {
		fmt.Print(storage.FormatInstantDedupReport(report))
	}
	if err != nil {
		log.Fatalf("instant dedup: %v (completed windows are committed; rerun resumes)", err)
	}
	if *apply && report.RowsDeleted > 0 {
		fmt.Println("\nDirty dates are queued in the cache journal (and hdbt_dirty when enrolled).")
		fmt.Println("The server repairs them on its next Today pass (any sync) or at startup.")
	}
}

func openTenantDB(ctx context.Context, dbURL, schema string) (*storage.DB, error) {
	isolation, err := tenants.ParseTenantIsolationConfig(os.LookupEnv)
	if err != nil {
		return nil, fmt.Errorf("parse tenant isolation config: %w", err)
	}
	if !isolation.Enabled {
		if schema == "" {
			return storage.New(ctx, dbURL)
		}
		return storage.NewWithSchema(ctx, dbURL, schema)
	}
	if schema == "" {
		return nil, fmt.Errorf("--schema is required when tenant database isolation is enabled")
	}
	reg, err := registry.New(ctx, isolation.RegistryDSN)
	if err != nil {
		return nil, fmt.Errorf("open registry: %w", err)
	}
	defer reg.Close()
	user, err := reg.GetBySchema(ctx, schema)
	if err != nil {
		return nil, fmt.Errorf("resolve tenant schema: %w", err)
	}
	password, err := isolation.Credentials.Derive(user.TenantID, user.DBRole, user.DBCredentialVersion)
	if err != nil {
		return nil, fmt.Errorf("derive restricted tenant credential: %w", err)
	}
	return storage.NewRestrictedTenant(ctx, isolation.TenantDSNBase, user.DBRole, password, user.SchemaName)
}
