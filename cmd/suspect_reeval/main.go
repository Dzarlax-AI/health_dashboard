// Command suspect_reeval re-derives metric_points suspect flags under the
// stage 3 rule (leave-date-out, per-source baseline, ascending replay;
// body_mass and vo2_max no longer swept). Changing existing flags is a data
// migration: it defaults to a read-only dry run and needs --apply plus a
// journal table, which records every changed point so --revert can undo the
// run. Affected dates are marked dirty through the normal cache journal.
//
//	DATABASE_URL=postgres://... go run ./cmd/suspect_reeval --schema health
//	DATABASE_URL=postgres://... go run ./cmd/suspect_reeval --schema health \
//	    --apply --journal-table metric_points_suspect_reeval_journal
//	DATABASE_URL=postgres://... go run ./cmd/suspect_reeval --schema health \
//	    --revert reeval-20261208T120000Z --journal-table metric_points_suspect_reeval_journal
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	apply := flag.Bool("apply", false, "Write the re-evaluated flags; default is a read-only dry run")
	from := flag.String("from", "", "First local date (YYYY-MM-DD) to re-evaluate; default the metric's first date")
	to := flag.String("to", "", "Last local date (YYYY-MM-DD), inclusive; default tenant-local today")
	flag.Var(&metrics, "metric", "Metric to process (repeatable or comma-separated); default all swept and retired metrics")
	journal := flag.String("journal-table", "", "Required with --apply and --revert: tenant table that records each changed point")
	runID := flag.String("run-id", "", "Name of the applied run in the journal (must be new); default reeval-<UTC timestamp>-<random>")
	revert := flag.String("revert", "", "Undo the applied run with this id (needs --journal-table)")
	examples := flag.Int("examples", 10, "Example changes reported per metric")
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatalf("unexpected arguments: %v", flag.Args())
	}
	if *revert != "" && (*apply || *runID != "" || *from != "" || *to != "" || len(metrics) != 0) {
		log.Fatal("--revert takes only --journal-table (no --apply, --run-id, --from, --to or --metric)")
	}
	if *runID != "" && !*apply {
		log.Fatal("--run-id requires --apply")
	}
	if (*apply || *revert != "") && *journal == "" {
		log.Fatal("--apply and --revert require --journal-table")
	}
	if !*apply && *revert == "" && *journal != "" {
		log.Fatal("--journal-table requires --apply or --revert")
	}
	if *apply && *runID == "" {
		// The id is reserved in <journal-table>_runs before the first write;
		// a reused id is rejected there.
		suffix := make([]byte, 4)
		if _, err := rand.Read(suffix); err != nil {
			log.Fatalf("run id: %v", err)
		}
		*runID = "reeval-" + time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(suffix)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := openTenantDB(ctx, dbURL, *schema)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()

	report, err := db.ReevaluateSuspectFlags(ctx, storage.SuspectReevalOptions{
		From: *from, To: *to, Metrics: metrics, Apply: *apply,
		JournalTable: *journal, RunID: *runID, RevertRun: *revert, ExampleLimit: *examples,
	})
	if report != nil {
		fmt.Print(storage.FormatSuspectReevalReport(report))
	}
	if err != nil {
		log.Fatalf("suspect re-evaluation: %v (months already applied are committed and journalled; --revert undoes them)", err)
	}
	if *apply || *revert != "" {
		fmt.Println("\nDirty dates are queued in the cache journal (and hdbt_dirty when enrolled).")
		fmt.Println("The server repairs them on its next Today pass (any sync) or at startup.")
		if *apply {
			fmt.Printf("Undo with: --revert %s --journal-table %s\n", *runID, *journal)
		}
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
