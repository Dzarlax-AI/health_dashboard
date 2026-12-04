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
	"regexp"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the tenant-local date must not silently fall back to UTC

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
	failed, err := run(context.Background(), os.Args[1:], os.Stdout)
	if err != nil {
		log.Fatal(err)
	}
	if failed {
		os.Exit(1)
	}
}

func run(parent context.Context, args []string, out io.Writer) (bool, error) {
	flags := flag.NewFlagSet("sleep_rollout_eligibility", flag.ContinueOnError)
	dsn := flags.String("dsn", "", "PostgreSQL DSN, admin or restricted tenant login (prefer "+dsnEnv+"; command lines are visible in ps)")
	schema := flags.String("schema", "", "one tenant schema to report on")
	all := flags.Bool("all", false, "report on every active tenant in health_registry.users (needs a login that can read the registry and all schemas)")
	asJSON := flags.Bool("json", false, "print JSON instead of text")
	limit := flags.Int("list-limit", storage.DefaultSleepRolloutEligibilityListLimit, "maximum dates printed per list (most recent are kept)")
	asOf := flags.String("as-of", "", "RFC3339 time to simulate as now; the report is labelled a simulation and never reports a switch decision")
	assume := flags.String("assume-flags", "", "comma list of switch-process flags to evaluate: V2,GO_PROJECTION,SERVE (default: unverified)")
	evidence := flags.Bool("evidence", false, "compute the legacy tuple-version fingerprint the switch compares (scans all input tables)")
	evidenceTimeout := flags.Duration("evidence-timeout", storage.DefaultSleepRolloutEvidenceTimeout, "statement and lock timeout for --evidence; a timeout marks the report incomplete")
	fullAudit := flags.Bool("full-audit", false, "run the per-day legacy audit even when cheap blockers already decide")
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
	var simulated time.Time
	simulate := false
	flags.Visit(func(f *flag.Flag) { simulate = simulate || f.Name == "as-of" })
	if simulate {
		t, err := time.Parse(time.RFC3339, *asOf)
		if err != nil {
			return false, errors.New("invalid --as-of")
		}
		simulated = t
	}
	assumed, err := parseAssumedFlags(*assume)
	if err != nil {
		return false, err
	}
	if *evidenceTimeout <= 0 {
		return false, errors.New("--evidence-timeout must be positive")
	}
	// Library helpers log some database errors verbatim; the report must not.
	previousLog := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(previousLog)
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	type target struct {
		profile, schema string
		registry        *storage.RegistryTenant
	}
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
		for i := range listed {
			targets = append(targets, target{listed[i].Profile, listed[i].Schema, &listed[i]})
		}
	} else {
		targets = []target{{schema: *schema}}
	}

	var reports []tenantReport
	failed := false
	for _, t := range targets {
		entry := tenantReport{Profile: safeProfileLabel(t.profile), Schema: t.schema}
		if !storage.ValidSleepRolloutReportSchema(t.schema) {
			entry.Schema = "(invalid schema name)"
			entry.Error = "registry schema name is not a plain identifier; skipped"
		} else if db, err := storage.OpenSleepRolloutReportDB(ctx, *dsn, t.schema); err != nil {
			entry.Error = err.Error()
		} else {
			report, err := db.SleepRolloutEligibility(ctx, storage.SleepRolloutEligibilityOptions{
				Simulate: simulate, Now: simulated, ListLimit: *limit, AssumeFlags: assumed, WithEvidence: *evidence,
				EvidenceTimeout: *evidenceTimeout, FullAudit: *fullAudit, Registry: t.registry})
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

var profileLabel = regexp.MustCompile(`^[A-Za-z0-9_.@+-]{1,64}$`)

// safeProfileLabel keeps registry profile names that are plain labels and
// replaces anything else so it cannot alter the output layout.
func safeProfileLabel(profile string) string {
	if profile == "" || profileLabel.MatchString(profile) {
		return profile
	}
	return "(invalid profile label)"
}

func parseAssumedFlags(value string) (*storage.SleepRolloutFlags, error) {
	if value == "" {
		return nil, nil
	}
	flags := &storage.SleepRolloutFlags{}
	for _, name := range strings.Split(value, ",") {
		switch strings.TrimSpace(name) {
		case "V2":
			flags.SleepV2 = true
		case "GO_PROJECTION":
			flags.GoProjection = true
		case "SERVE":
			flags.Serve = true
		default:
			return nil, errors.New("--assume-flags accepts V2, GO_PROJECTION and SERVE")
		}
	}
	return flags, nil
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
	label := ""
	if r.Simulation {
		label = " [SIMULATION: tenant date is --as-of, not live]"
	}
	fmt.Fprintf(out, "  data readiness: %s%s\n", strings.ToUpper(r.DataReadiness.Path), label)
	for _, reason := range r.DataReadiness.Reasons {
		fmt.Fprintf(out, "    reason: %s\n", reason)
	}
	for _, note := range r.DataReadiness.Notes {
		fmt.Fprintf(out, "    note: %s\n", note)
	}
	sw := r.SwitchEligibility
	fmt.Fprintf(out, "  switch eligibility: %s", strings.ToUpper(sw.Status))
	if sw.Path != "" {
		fmt.Fprintf(out, " (path %s)", sw.Path)
	}
	fmt.Fprintln(out)
	if len(sw.RequiredFlags) > 0 {
		fmt.Fprintf(out, "    required flags: %s\n", strings.Join(sw.RequiredFlags, " "))
	}
	for _, reason := range sw.Reasons {
		fmt.Fprintf(out, "    reason: %s\n", reason)
	}
	if alt := r.LegacyAlternative; alt != nil {
		if len(alt.Reasons) == 0 {
			fmt.Fprintln(out, "  legacy alternative (projection flag off): READY")
		} else {
			fmt.Fprintln(out, "  legacy alternative (projection flag off): NOT READY")
			for _, reason := range alt.Reasons {
				fmt.Fprintf(out, "    reason: %s\n", reason)
			}
		}
	}
	if r.Incomplete != "" {
		fmt.Fprintf(out, "  INCOMPLETE: %s\n", r.Incomplete)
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
	fmt.Fprintf(out, "  sleep_duration_comparison_enabled: %t\n", r.DurationComparisonEnabled)
	if r.AuditSkipped != "" {
		fmt.Fprintf(out, "  audit skipped: %s\n", r.AuditSkipped)
	}
	if a := r.Audit; a != nil {
		fmt.Fprintf(out, "  audit (%s) %s..%s: expected=%d matched=%d unowned=%d missing=%d mismatched=%d pending_candidates=%d projection_ready=%t verified_projection=%d\n",
			a.Kind, a.From, a.Through, a.ExpectedDates, a.MatchedDates, a.UnownedDates, a.MissingResults, a.MismatchedResults,
			a.PendingCandidates, a.ProjectionReady, a.VerifiedProjectionDates)
		if a.Evidence != "" {
			fmt.Fprintf(out, "    evidence=%s\n", a.Evidence)
		}
	}
	fmt.Fprintf(out, "  dates verified: %s\n  dates unowned: %s\n  dates retained-unknown: %s\n  dates pending (path semantics): %s\n  dates missing-result: %s\n  dates mismatched: %s\n",
		dateList(r.Dates.Verified), dateList(r.Dates.Unowned), dateList(r.Dates.RetainedUnknown),
		dateList(r.Dates.Pending), dateList(r.Dates.MissingResult), dateList(r.Dates.Mismatched))
	u := r.TenantBacklog
	fmt.Fprintf(out, "  tenant-wide backlog: candidate_packets=%s observation_packets=%s mixed_pending=%d mixed_failed=%d health_records_pending=%d revision_bound_selections=%d legacy_dirty=%s\n\n",
		dateList(u.PendingCandidatePackets), dateList(u.PendingObservationPackets), u.PendingMixedBatches, u.FailedMixedBatches,
		u.PendingHealthRecords, u.RevisionBoundSelections, dateList(u.PendingLegacyDates))
}
