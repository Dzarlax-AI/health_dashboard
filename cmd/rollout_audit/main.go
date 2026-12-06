// Command rollout_audit produces switch evidence for a rollout node and
// switches the node through the shared rollout interface. Sleep is the only
// node today.
//
//	rollout_audit audit  -node sleep -schema S -tenant UUID -from D -through D [-out FILE]
//	rollout_audit switch -node sleep -schema S -tenant UUID -from D -through D -evidence E|@AUDIT.json -mode serve|off
//	rollout_audit ordinary-reads -node sleep -schema S -tenant UUID [-out FILE]
//	rollout_audit ordinary-reads -node sleep -schema S -tenant UUID -evidence E|@PLAN.json
//	rollout_audit trace -node sleep -schema S -tenant UUID [-days N]
//
// trace runs the server's sleep readers (briefing, readiness history, sleep
// summary) read-only under this process's HEALTH_SLEEP_* flags and prints
// which path (served, projection, legacy) answered each date, with latency.
// Run it with the same flag values as the server.
//
// ordinary-reads without -evidence prints the plan of the return to ordinary
// reads (what it clears and its evidence) and writes nothing. With the plan's
// evidence it clears the publication's projection and the prepared
// sleep_go_projection setting in one fenced transaction. Serve must be rolled
// back with switch -mode off first.
//
// The database login is the tenant's restricted role, given as a single-socket
// DSN in ROLLOUT_AUDIT_DATABASE_URL (SLEEP_SHADOW_DATABASE_URL is accepted too).
// Exit codes: 0 ready (audit), switched or planned/applied, 3 audit not ready
// (report still written), 1 error, 2 usage.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"health-receiver/internal/rolloutcli"
	"health-receiver/internal/storage"
)

const (
	exitOK       = 0
	exitError    = 1
	exitUsage    = 2
	exitNotReady = 3
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, time.Now)
	stop()
	os.Exit(code)
}

// auditOutput is the operator-facing wrapper; as_of is not a storage field.
type auditOutput struct {
	AsOf time.Time `json:"as_of"`
	storage.RolloutAudit
}

type options struct {
	node, schema, tenant, from, through string
	out, evidence, mode                 string
	days                                int
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, now func() time.Time) int {
	if len(args) == 0 || (args[0] != "audit" && args[0] != "switch" && args[0] != "ordinary-reads" && args[0] != "trace") {
		fmt.Fprintln(stderr, "usage: rollout_audit audit|switch|ordinary-reads|trace -node NODE -schema S -tenant UUID [-from D -through D] ...")
		return exitUsage
	}
	command := args[0]
	var opt options
	flags := flag.NewFlagSet("rollout_audit "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opt.node, "node", "", "rollout node: "+nodeList())
	flags.StringVar(&opt.schema, "schema", "", "tenant schema")
	flags.StringVar(&opt.tenant, "tenant", "", "tenant UUID")
	if command != "ordinary-reads" && command != "trace" {
		flags.StringVar(&opt.from, "from", "", "first date, YYYY-MM-DD")
		flags.StringVar(&opt.through, "through", "", "last date, YYYY-MM-DD")
	}
	switch command {
	case "audit":
		flags.StringVar(&opt.out, "out", "", "write the report to this file instead of stdout")
	case "trace":
		flags.IntVar(&opt.days, "days", storage.DefaultReadinessHistoryDays, "readiness history and sleep summary days")
	case "ordinary-reads":
		flags.StringVar(&opt.out, "out", "", "write the plan to this file instead of stdout")
		flags.StringVar(&opt.evidence, "evidence", "", "evidence from the reviewed plan, or @plan.json; omit to plan only")
	default:
		flags.StringVar(&opt.evidence, "evidence", "", "evidence from the reviewed audit, or @audit.json")
		flags.StringVar(&opt.mode, "mode", "", "serve or off")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if err := opt.validate(command, flags.NArg()); err != nil {
		fmt.Fprintln(stderr, "rollout_audit:", err)
		return exitUsage
	}
	code, err := execute(ctx, command, opt, stdout, now)
	if err != nil {
		fmt.Fprintln(stderr, "rollout_audit:", err)
		if code == exitOK {
			code = exitError
		}
	}
	return code
}

func nodeList() string {
	names := make([]string, 0)
	for _, node := range storage.RolloutNodes() {
		names = append(names, string(node))
	}
	return strings.Join(names, ", ")
}

func (o options) validate(command string, positional int) error {
	if positional != 0 {
		return errors.New("unexpected positional arguments")
	}
	known := false
	for _, node := range storage.RolloutNodes() {
		known = known || string(node) == o.node
	}
	if !known {
		return fmt.Errorf("unknown node %q; known nodes: %s", o.node, nodeList())
	}
	if command == "trace" {
		if o.schema == "" || o.tenant == "" || o.days < 1 || o.days > storage.MaxReadinessHistoryDays {
			return errors.New("-schema and -tenant are required; -days must be 1..365")
		}
		return nil
	}
	if command == "ordinary-reads" {
		if o.schema == "" || o.tenant == "" {
			return errors.New("-schema and -tenant are required")
		}
		if o.evidence != "" && o.out != "" {
			return errors.New("-out writes a plan; it cannot be combined with -evidence")
		}
		return nil
	}
	if o.schema == "" || o.tenant == "" || o.from == "" || o.through == "" {
		return errors.New("-schema, -tenant, -from and -through are required")
	}
	if command == "switch" {
		if o.evidence == "" || (o.mode != "serve" && o.mode != "off") {
			return errors.New("switch requires -evidence and -mode serve|off")
		}
	}
	return nil
}

func execute(ctx context.Context, command string, opt options, stdout io.Writer, now func() time.Time) (int, error) {
	dsn := os.Getenv("ROLLOUT_AUDIT_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("SLEEP_SHADOW_DATABASE_URL")
	}
	if dsn == "" {
		return exitError, errors.New("set ROLLOUT_AUDIT_DATABASE_URL to the tenant's restricted PostgreSQL login")
	}
	evidence := opt.evidence
	if command == "switch" || (command == "ordinary-reads" && evidence != "") {
		var err error
		if evidence, err = resolveEvidence(opt.evidence); err != nil {
			return exitError, err
		}
	}
	startup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	db, tenant, err := rolloutcli.OpenTenant(startup, dsn, opt.tenant, opt.schema)
	if err != nil {
		return exitError, err
	}
	defer db.Close()
	node := storage.RolloutNode(opt.node)

	if command == "trace" {
		report, err := db.TraceSleepServing(ctx, opt.days)
		if err != nil {
			return exitError, err
		}
		return exitOK, json.NewEncoder(stdout).Encode(report)
	}

	if command == "ordinary-reads" {
		var result storage.RolloutOrdinaryReads
		if evidence == "" {
			result, err = db.PlanRolloutOrdinaryReads(ctx, node, tenant)
		} else {
			result, err = db.ReturnRolloutToOrdinaryReads(ctx, node, tenant, evidence)
		}
		if err != nil {
			return exitError, err
		}
		payload, err := json.Marshal(struct {
			AsOf time.Time `json:"as_of"`
			storage.RolloutOrdinaryReads
		}{now().UTC(), result})
		if err != nil {
			return exitError, err
		}
		return exitOK, writeOutput(opt.out, stdout, append(payload, '\n'))
	}

	if command == "switch" {
		publication, err := db.SwitchRollout(ctx, node, tenant, opt.from, opt.through, evidence, opt.mode == "serve")
		if err != nil {
			return exitError, err
		}
		return exitOK, json.NewEncoder(stdout).Encode(publication)
	}

	audit, err := db.AuditRollout(ctx, node, tenant, opt.from, opt.through)
	if err != nil {
		return exitError, err
	}
	payload, err := json.Marshal(auditOutput{AsOf: now().UTC(), RolloutAudit: audit})
	if err != nil {
		return exitError, err
	}
	if err := writeOutput(opt.out, stdout, append(payload, '\n')); err != nil {
		return exitError, err
	}
	if !audit.Ready {
		return exitNotReady, nil
	}
	return exitOK, nil
}

func writeOutput(path string, stdout io.Writer, payload []byte) error {
	if path != "" {
		return os.WriteFile(path, payload, 0o600)
	}
	_, err := stdout.Write(payload)
	return err
}

// resolveEvidence accepts the bare evidence string or @file naming a report
// written by the audit command.
func resolveEvidence(value string) (string, error) {
	path, ok := strings.CutPrefix(value, "@")
	if !ok {
		return value, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var report struct {
		Evidence string `json:"evidence"`
	}
	if err := json.Unmarshal(raw, &report); err != nil || report.Evidence == "" {
		return "", fmt.Errorf("%s holds no audit evidence", path)
	}
	return report.Evidence, nil
}
