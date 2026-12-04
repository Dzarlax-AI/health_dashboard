// Command sleep_rollout_eligibility prints, per tenant schema, which sleep
// rollout transition path (legacy-switch, revision-bound or none) the tenant is
// eligible for. It is strictly read-only: the session is forced to
// default_transaction_read_only=on and every report runs in BEGIN READ ONLY.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"health-receiver/internal/storage"
)

const dsnEnv = "SLEEP_ELIGIBILITY_DATABASE_URL"

type tenantReport struct {
	Profile string                           `json:"profile,omitempty"`
	Schema  string                           `json:"schema"`
	Error   string                           `json:"error,omitempty"`
	Report  *storage.SleepRolloutEligibility `json:"report,omitempty"`
}

func main() {
	failed, err := run(context.Background(), os.Args[1:], os.Stdout, time.Now)
	if err != nil {
		log.Fatal(err)
	}
	if failed {
		os.Exit(1)
	}
}

func run(parent context.Context, args []string, out io.Writer, clock func() time.Time) (bool, error) {
	flags := flag.NewFlagSet("sleep_rollout_eligibility", flag.ContinueOnError)
	dsn := flags.String("dsn", "", "PostgreSQL DSN, admin or restricted tenant login (prefer "+dsnEnv+"; command lines are visible in ps)")
	schema := flags.String("schema", "", "one tenant schema to report on")
	all := flags.Bool("all", false, "report on every active tenant in health_registry.users (needs a login that can read the registry and all schemas)")
	asJSON := flags.Bool("json", false, "print JSON instead of text")
	limit := flags.Int("list-limit", storage.DefaultSleepRolloutEligibilityListLimit, "maximum dates printed per list (most recent are kept)")
	asOf := flags.String("as-of", "", "RFC3339 time to use as now (default: current time)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return false, nil
		}
		return false, err
	}
	if flags.NArg() != 0 {
		return false, errors.New("unexpected positional arguments")
	}
	if *dsn == "" {
		*dsn = os.Getenv(dsnEnv)
	}
	if *dsn == "" {
		return false, fmt.Errorf("set --dsn or %s", dsnEnv)
	}
	if *all == (*schema != "") {
		return false, errors.New("choose exactly one of --schema or --all")
	}
	if *schema != "" && !storage.ValidSleepRolloutReportSchema(*schema) {
		return false, errors.New("invalid --schema")
	}
	if *limit < 1 {
		return false, errors.New("--list-limit must be positive")
	}
	now := clock()
	if *asOf != "" {
		t, err := time.Parse(time.RFC3339, *asOf)
		if err != nil {
			return false, errors.New("invalid --as-of")
		}
		now = t
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	type target struct{ profile, schema string }
	var targets []target
	if *all {
		registry, err := storage.OpenSleepRolloutReportDB(ctx, *dsn, "")
		if err != nil {
			return false, err
		}
		listed, err := registry.ListRegistryTenants(ctx)
		registry.Close()
		if err != nil {
			return false, fmt.Errorf("read registry: %s", storage.SafeSleepRolloutReportError(err))
		}
		for _, t := range listed {
			targets = append(targets, target{t.Profile, t.Schema})
		}
	} else {
		targets = []target{{"", *schema}}
	}

	var reports []tenantReport
	failed := false
	for _, t := range targets {
		entry := tenantReport{Profile: t.profile, Schema: t.schema}
		if !storage.ValidSleepRolloutReportSchema(t.schema) {
			entry.Error = "registry schema name is not a plain identifier; skipped"
		} else if db, err := storage.OpenSleepRolloutReportDB(ctx, *dsn, t.schema); err != nil {
			entry.Error = err.Error()
		} else {
			report, err := db.SleepRolloutEligibility(ctx, storage.SleepRolloutEligibilityOptions{Now: now, ListLimit: *limit})
			db.Close()
			if err != nil {
				entry.Error = storage.SafeSleepRolloutReportError(err)
			} else {
				entry.Report = &report
			}
		}
		failed = failed || entry.Error != ""
		reports = append(reports, entry)
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return failed, enc.Encode(reports)
	}
	for _, entry := range reports {
		renderText(out, entry)
	}
	return failed, nil
}

func dateList(d storage.SleepRolloutEligibilityDates) string {
	if d.Count == 0 {
		return "0"
	}
	more := ""
	if d.Truncated {
		more = fmt.Sprintf(" (latest %d shown)", len(d.Dates))
	}
	return fmt.Sprintf("%d%s: %s", d.Count, more, strings.Join(d.Dates, " "))
}

func renderText(out io.Writer, entry tenantReport) {
	name := entry.Schema
	if entry.Profile != "" {
		name = entry.Profile + " (" + entry.Schema + ")"
	}
	fmt.Fprintf(out, "== %s\n", name)
	if entry.Error != "" {
		fmt.Fprintf(out, "  ERROR: %s\n\n", entry.Error)
		return
	}
	r := entry.Report
	fmt.Fprintf(out, "  decision: %s\n", strings.ToUpper(r.Decision.Path))
	for _, reason := range r.Decision.Reasons {
		fmt.Fprintf(out, "    reason: %s\n", reason)
	}
	for _, note := range r.Decision.Notes {
		fmt.Fprintf(out, "    note: %s\n", note)
	}
	fmt.Fprintf(out, "  today: %s (%s)\n  rollout mode: %s\n", r.Today, r.Timezone, r.Mode)
	p := r.Publication
	fmt.Fprintf(out, "  publication: present=%t active=%t revision_bound=%t window=%s..%s %s\n", p.Present, p.Active, p.RevisionBound, p.From, p.Through, p.Problem)
	j := r.Projection
	fmt.Fprintf(out, "  sleep_go_projection: configured=%t origin=%s valid=%t window=%s..%s dates=%d sources=%d %s\n",
		j.Configured, j.Origin, j.Valid, j.From, j.Through, j.Dates, j.Sources, j.Problem)
	if r.PreparationWindow != nil {
		fmt.Fprintf(out, "  preparation window: %s..%s\n", r.PreparationWindow.From, r.PreparationWindow.Through)
	}
	f := r.ProcessFlags
	fmt.Fprintf(out, "  process flags (this process): V2=%t GO_PROJECTION=%t SERVE=%t EARLY_OBSERVATIONS=%t\n",
		f.SleepV2Enabled, f.GoProjectionEnabled, f.ServeEnabled, f.EarlyObservations)
	fmt.Fprintf(out, "  sleep_duration_comparison_enabled: %t\n", r.DurationComparisonEnabled)
	if a := r.Audit; a != nil {
		fmt.Fprintf(out, "  audit (%s) %s..%s: expected=%d matched=%d unowned=%d missing=%d mismatched=%d pending_candidates=%d projection_ready=%t verified_projection=%d\n    evidence=%s\n",
			a.Kind, a.From, a.Through, a.ExpectedDates, a.MatchedDates, a.UnownedDates, a.MissingResults, a.MismatchedResults,
			a.PendingCandidates, a.ProjectionReady, a.VerifiedProjectionDates, a.Evidence)
	}
	fmt.Fprintf(out, "  dates verified: %s\n  dates unowned: %s\n  dates retained-unknown: %s\n  dates pending: %s\n  dates missing-result: %s\n  dates mismatched: %s\n",
		dateList(r.Dates.Verified), dateList(r.Dates.Unowned), dateList(r.Dates.RetainedUnknown),
		dateList(r.Dates.Pending), dateList(r.Dates.MissingResult), dateList(r.Dates.Mismatched))
	u := r.Unfinished
	fmt.Fprintf(out, "  unfinished: candidate_packets=%d observation_packets=%d mixed_pending=%d mixed_failed=%d health_records_pending=%d revision_bound_selections=%d legacy_dirty=%s\n\n",
		u.PendingPackets, u.PendingObservationPackets, u.PendingMixedBatches, u.FailedMixedBatches,
		u.PendingHealthRecords, u.RevisionBoundSelections, dateList(u.PendingLegacyDates))
}
