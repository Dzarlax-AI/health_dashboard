package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// This file backs the read-only sleep rollout eligibility report. It never
// writes: the pool is forced read-only at the session level and every report
// runs inside BEGIN READ ONLY that is only ever rolled back. It reuses the
// production audit and loaders; the only logic it adds is composing their
// results into a path decision.

// DefaultSleepRolloutEligibilityListLimit bounds each printed date list.
const DefaultSleepRolloutEligibilityListLimit = 31

const (
	SleepRolloutPathLegacySwitch  = "legacy-switch"
	SleepRolloutPathRevisionBound = "revision-bound"
	SleepRolloutPathNone          = "none"
)

// SleepRolloutEligibilityDates is a bounded list: the most recent dates, ascending.
type SleepRolloutEligibilityDates struct {
	Count     int      `json:"count"`
	Dates     []string `json:"dates"`
	Truncated bool     `json:"truncated,omitempty"`
}

type SleepRolloutEligibilityProjection struct {
	Configured bool   `json:"configured"`
	Origin     string `json:"origin,omitempty"` // "publication" or "setting"
	From       string `json:"from,omitempty"`
	Through    string `json:"through,omitempty"`
	Dates      int    `json:"dates,omitempty"`
	Sources    int    `json:"sources,omitempty"`
	Valid      bool   `json:"valid"`
	Problem    string `json:"problem,omitempty"`
}

type SleepRolloutEligibilityPublication struct {
	Present       bool   `json:"present"`
	Active        bool   `json:"active"`
	RevisionBound bool   `json:"revision_bound"`
	From          string `json:"from,omitempty"`
	Through       string `json:"through,omitempty"`
	Problem       string `json:"problem,omitempty"`
}

type SleepRolloutEligibilityFlags struct {
	SleepV2Enabled        bool `json:"HEALTH_SLEEP_V2_ENABLED"`
	GoProjectionEnabled   bool `json:"HEALTH_SLEEP_GO_PROJECTION_ENABLED"`
	ServeEnabled          bool `json:"HEALTH_SLEEP_SERVE_ENABLED"`
	EarlyObservations     bool `json:"HEALTH_SLEEP_EARLY_OBSERVATIONS_ENABLED"`
	ObservedInThisProcess bool `json:"observed_in_report_process"`
}

type SleepRolloutEligibilityDateSets struct {
	Verified        SleepRolloutEligibilityDates `json:"verified"`
	Unowned         SleepRolloutEligibilityDates `json:"unowned"`
	RetainedUnknown SleepRolloutEligibilityDates `json:"retained_unknown"`
	Pending         SleepRolloutEligibilityDates `json:"pending"`
	MissingResult   SleepRolloutEligibilityDates `json:"missing_result"`
	Mismatched      SleepRolloutEligibilityDates `json:"mismatched"`
}

type SleepRolloutEligibilityUnfinished struct {
	PendingPackets            int                          `json:"pending_candidate_packets"`
	PendingObservationPackets int                          `json:"pending_observation_packets"`
	PendingPacketDates        SleepRolloutEligibilityDates `json:"pending_candidate_packet_dates"`
	PendingMixedBatches       int                          `json:"pending_mixed_batches"`
	FailedMixedBatches        int                          `json:"failed_mixed_batches"`
	PendingLegacyDates        SleepRolloutEligibilityDates `json:"pending_legacy_dates"`
	PendingHealthRecords      int                          `json:"pending_health_records"`
	RevisionBoundSelections   int                          `json:"revision_bound_selection_dates"`
}

// SleepRolloutEligibilityAudit carries the counters of the audit that decided
// the path. Kind is "revision-bound" or "legacy".
type SleepRolloutEligibilityAudit struct {
	Kind                    string `json:"kind"`
	From                    string `json:"from"`
	Through                 string `json:"through"`
	Evidence                string `json:"evidence"`
	ExpectedDates           int    `json:"expected_dates"`
	MatchedDates            int    `json:"matched_dates"`
	UnownedDates            int    `json:"unowned_dates"`
	MissingResults          int    `json:"missing_results"`
	MismatchedResults       int    `json:"mismatched_results"`
	PendingCandidates       int    `json:"pending_candidates"`
	ProjectionReady         bool   `json:"projection_ready"`
	VerifiedProjectionDates int    `json:"verified_projection_dates"`
}

type SleepRolloutEligibilityDecision struct {
	Path    string   `json:"path"`
	Reasons []string `json:"reasons"`
	Notes   []string `json:"notes,omitempty"`
}

type SleepRolloutEligibility struct {
	Today                     string                             `json:"today"`
	Timezone                  string                             `json:"timezone"`
	Mode                      string                             `json:"rollout_mode"`
	Publication               SleepRolloutEligibilityPublication `json:"publication"`
	Projection                SleepRolloutEligibilityProjection  `json:"sleep_go_projection"`
	PreparationWindow         *sleepRolloutWindow                `json:"preparation_window,omitempty"`
	DurationComparisonEnabled bool                               `json:"sleep_duration_comparison_enabled"`
	ProcessFlags              SleepRolloutEligibilityFlags       `json:"process_flags"`
	Audit                     *SleepRolloutEligibilityAudit      `json:"audit,omitempty"`
	Dates                     SleepRolloutEligibilityDateSets    `json:"dates"`
	Unfinished                SleepRolloutEligibilityUnfinished  `json:"unfinished_work"`
	Decision                  SleepRolloutEligibilityDecision    `json:"decision"`
}

type SleepRolloutEligibilityOptions struct {
	Now       time.Time
	ListLimit int
}

// RevisionBoundServable is the revision-bound serve gate used by
// SwitchSleepRollout (sleep_rollout_publication.go, sleep_rollout_transition.go):
// no owned date may miss a result generation, and at least one date must be
// verified. It is a copy of the inline expression in those writers, kept here so
// the report cannot drift silently from the report's own tests; the writers are
// intentionally untouched.
func (r SleepRolloutAudit) RevisionBoundServable() bool {
	return r.ProjectionReady && r.VerifiedProjectionDates > 0
}

// LegacyPreparationComplete mirrors the legacy gate of SwitchSleepRollout over
// the audit counters (the transaction-level gates are evaluated separately).
func (r SleepRolloutAudit) LegacyPreparationComplete() bool {
	return r.ExpectedDates > 0 && r.MatchedDates == r.ExpectedDates && r.UnownedDates == 0 &&
		r.PendingMixedBatches == 0 && r.FailedMixedBatches == 0 && r.PendingCandidates == 0
}

// SleepRolloutReportDB is a pool that can only read.
type SleepRolloutReportDB struct {
	pool *pgxpool.Pool
}

var sleepRolloutReportSchemaName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// ValidSleepRolloutReportSchema accepts plain lower-case identifiers only.
func ValidSleepRolloutReportSchema(schema string) bool {
	return sleepRolloutReportSchemaName.MatchString(schema)
}

// OpenSleepRolloutReportDB connects with default_transaction_read_only=on and
// refuses to continue when the server does not confirm it. schema may be empty
// (registry listing). Both an admin and a restricted tenant login work.
func OpenSleepRolloutReportDB(ctx context.Context, dsn, schema string) (*SleepRolloutReportDB, error) {
	if schema != "" && !ValidSleepRolloutReportSchema(schema) {
		return nil, errors.New("invalid schema name")
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid database configuration")
	}
	config.MaxConns = 2
	config.MinConns = 0
	config.MaxConnIdleTime = time.Minute
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = make(map[string]string)
	}
	config.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	if schema != "" {
		config.ConnConfig.RuntimeParams["search_path"] = schema
	}
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		var value string
		if err := conn.QueryRow(ctx, `SHOW default_transaction_read_only`).Scan(&value); err != nil {
			return err
		}
		if value != "on" {
			return errors.New("refusing to run: the session is not read-only")
		}
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, errors.New("database connection failed")
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database connection failed: %s", SafeSleepRolloutReportError(err))
	}
	return &SleepRolloutReportDB{pool: pool}, nil
}

func (d *SleepRolloutReportDB) Close() { d.pool.Close() }

// RegistryTenant is a profile and its schema from health_registry.users.
type RegistryTenant struct{ Profile, Schema string }

// ListRegistryTenants reads active profiles from the registry, read-only.
func (d *SleepRolloutReportDB) ListRegistryTenants(ctx context.Context) ([]RegistryTenant, error) {
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	rows, err := tx.Query(ctx, `SELECT username,schema_name FROM health_registry.users
		WHERE provisioning_state='active' ORDER BY created_at ASC,schema_name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RegistryTenant
	for rows.Next() {
		var t RegistryTenant
		if err := rows.Scan(&t.Profile, &t.Schema); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SafeSleepRolloutReportError drops server-provided text, which may echo values.
func SafeSleepRolloutReportError(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return "database error SQLSTATE " + pgErr.Code
	}
	message := err.Error()
	if len(message) > 200 {
		message = message[:200]
	}
	return message
}

func processFlags() SleepRolloutEligibilityFlags {
	on := func(name string) bool { return os.Getenv(name) == "1" }
	return SleepRolloutEligibilityFlags{
		SleepV2Enabled: on("HEALTH_SLEEP_V2_ENABLED"), GoProjectionEnabled: on("HEALTH_SLEEP_GO_PROJECTION_ENABLED"),
		ServeEnabled: on("HEALTH_SLEEP_SERVE_ENABLED"), EarlyObservations: on("HEALTH_SLEEP_EARLY_OBSERVATIONS_ENABLED"),
		ObservedInThisProcess: true,
	}
}

func boundedDates(dates []string, limit int) SleepRolloutEligibilityDates {
	out := SleepRolloutEligibilityDates{Count: len(dates), Dates: []string{}}
	dates = slices.Clone(dates)
	slices.Sort(dates)
	if limit > 0 && len(dates) > limit {
		dates = dates[len(dates)-limit:]
		out.Truncated = true
	}
	out.Dates = append(out.Dates, dates...)
	return out
}

func settingValue(ctx context.Context, tx pgx.Tx, key string) (string, bool, error) {
	var value string
	err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, key).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

// SleepRolloutEligibility reports which transition path, if any, the tenant
// behind this pool is eligible for. One REPEATABLE READ read-only snapshot is
// used throughout and is always rolled back.
func (d *SleepRolloutReportDB) SleepRolloutEligibility(ctx context.Context, opts SleepRolloutEligibilityOptions) (SleepRolloutEligibility, error) {
	report := SleepRolloutEligibility{ProcessFlags: processFlags()}
	report.Decision.Reasons = []string{}
	if opts.ListLimit == 0 {
		opts.ListLimit = DefaultSleepRolloutEligibilityListLimit
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return report, err
	}
	defer tx.Rollback(context.Background())
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	loc := unit.reportTZLocation()
	report.Timezone = loc.String()
	report.Today = opts.Now.In(loc).Format(time.DateOnly)
	none := func(reason string) { report.Decision.Reasons = append(report.Decision.Reasons, reason) }

	// Settings.
	mode, modePresent, err := settingValue(ctx, tx, SleepRolloutModeSetting)
	if err != nil {
		return report, err
	}
	report.Mode = "unset"
	if modePresent {
		report.Mode = mode
	}
	comparison, _, err := settingValue(ctx, tx, sleepComparisonSetting)
	if err != nil {
		return report, err
	}
	report.DurationComparisonEnabled = comparison == "true"
	if raw, ok, err := settingValue(ctx, tx, sleepRolloutPreparationWindowSetting); err != nil {
		return report, err
	} else if ok {
		var window sleepRolloutWindow
		if json.Unmarshal([]byte(raw), &window) == nil {
			report.PreparationWindow = &window
		}
	}

	// Tenant contract and publication.
	identity, identityErr := ReadTenantIdentityMarker(ctx, tx, "")
	contractOK := identityErr == nil && identity.TenantID != uuid.Nil &&
		identity.SchemaContractVersion == SchemaContractVersion && identity.SchemaContractChecksum == SchemaContractChecksum()
	var publication *SleepRolloutPublication
	var publicationErr error
	publication, publicationErr = readSleepRolloutPublication(ctx, tx)
	if publicationErr != nil {
		report.Publication.Problem = "publication unreadable or disagrees with the rollout mode"
	}
	if publication != nil {
		report.Publication = SleepRolloutEligibilityPublication{Present: true, Active: publication.Active,
			RevisionBound: publication.Projection != nil, From: publication.From, Through: publication.Through}
	}

	// Projection: the publication's own, else the prepare-mode setting. The
	// loader is independent of the process flags; they are reported separately.
	var projection *sleepGoProjection
	rawProjection, projectionSet, err := settingValue(ctx, tx, SleepGoProjectionSetting)
	if err != nil {
		return report, err
	}
	report.Projection.Configured = projectionSet
	switch {
	case publication != nil && publication.Projection != nil:
		projection = publication.Projection
		report.Projection.Origin = "publication"
	case contractOK && mode == "prepare" && projectionSet:
		report.Projection.Origin = "setting"
		loaded, err := loadPreparedSleepGoProjection(ctx, tx)
		if err != nil {
			report.Projection.Problem = describeSleepProjectionProblem(rawProjection, err)
		} else {
			projection = loaded
		}
	}
	if projection != nil {
		report.Projection.Valid = true
		report.Projection.From, report.Projection.Through = projection.From, projection.Through
		report.Projection.Sources = len(projection.Sources)
		report.Projection.Dates = inclusiveDays(projection.From, projection.Through)
	}
	if projectionSet && mode != "prepare" && publication == nil {
		report.Decision.Notes = append(report.Decision.Notes, "sleep_go_projection setting is ignored while the rollout mode is not prepare")
	}

	if contractOK {
		if err := collectUnfinishedSleepRolloutWork(ctx, tx, &report, opts.ListLimit); err != nil {
			return report, err
		}
	}

	// Decision.
	switch {
	case identityErr != nil:
		none("tenant identity marker is missing or unreadable")
	case !contractOK:
		none("tenant identity or schema contract does not match this build")
	case publicationErr != nil:
		none(report.Publication.Problem)
	case !modePresent:
		none("rollout mode is unset (no sleep_rollout_mode setting); legacy and revision-bound preparation never started")
	case mode == "off":
		none("rollout mode is off; preparation must be enabled first")
	case mode == "serve":
		none("already serving (publication active); no transition is needed")
	case mode != "prepare":
		none("rollout mode has an unrecognized value")
	case projectionSet && projection == nil && report.Projection.Problem != "":
		none(report.Projection.Problem)
	case projection != nil:
		if err := decideRevisionBound(ctx, tx, &report, identity.TenantID, projection, opts.ListLimit); err != nil {
			return report, err
		}
	default:
		if err := decideLegacy(ctx, tx, unit, &report, identity.TenantID, opts.ListLimit); err != nil {
			return report, err
		}
	}
	if len(report.Decision.Reasons) == 0 {
		switch {
		case report.Audit != nil && report.Audit.Kind == "revision-bound":
			report.Decision.Path = SleepRolloutPathRevisionBound
		case report.Audit != nil && report.Audit.Kind == "legacy":
			report.Decision.Path = SleepRolloutPathLegacySwitch
		}
	}
	if report.Decision.Path == "" {
		report.Decision.Path = SleepRolloutPathNone
	}
	addFlagNotes(&report)
	return report, nil
}

func inclusiveDays(from, through string) int {
	first, firstErr := time.Parse(time.DateOnly, from)
	last, lastErr := time.Parse(time.DateOnly, through)
	if firstErr != nil || lastErr != nil || last.Before(first) {
		return 0
	}
	return int(last.Sub(first).Hours()/24) + 1
}

// describeSleepProjectionProblem explains a loader refusal with counts only.
func describeSleepProjectionProblem(raw string, loadErr error) string {
	var p sleepGoProjection
	if json.Unmarshal([]byte(raw), &p) == nil {
		dates := inclusiveDays(p.From, p.Through)
		if dates == 0 || dates > 14 || len(p.Sources) == 0 || len(p.Sources) > 16 {
			return fmt.Sprintf("projection window or source set rejected: %d dates (allowed 1-14), %d sources (allowed 1-16)", dates, len(p.Sources))
		}
	}
	return "projection rejected by the loader: " + SafeSleepRolloutReportError(loadErr)
}

func addFlagNotes(report *SleepRolloutEligibility) {
	f := report.ProcessFlags
	var missing []string
	need := func(name string, on bool) {
		if !on {
			missing = append(missing, name)
		}
	}
	switch report.Decision.Path {
	case SleepRolloutPathLegacySwitch:
		need("HEALTH_SLEEP_V2_ENABLED", f.SleepV2Enabled)
		need("HEALTH_SLEEP_SERVE_ENABLED", f.ServeEnabled)
	case SleepRolloutPathRevisionBound:
		need("HEALTH_SLEEP_V2_ENABLED", f.SleepV2Enabled)
		need("HEALTH_SLEEP_GO_PROJECTION_ENABLED", f.GoProjectionEnabled)
		need("HEALTH_SLEEP_SERVE_ENABLED", f.ServeEnabled)
	}
	if len(missing) > 0 {
		report.Decision.Notes = append(report.Decision.Notes, fmt.Sprintf(
			"flags not set in the report process and required for this path at switch time (and in the server): %v", missing))
	}
}

// Same queries as the audit for the mixed-batch counters; the decision itself
// uses the audit's own numbers.
func collectUnfinishedSleepRolloutWork(ctx context.Context, tx pgx.Tx, report *SleepRolloutEligibility, limit int) error {
	u := &report.Unfinished
	rows, err := tx.Query(ctx, `SELECT wake_date::text,(candidate ? 'observation') FROM sleep_rollout_packets WHERE applied_at IS NULL ORDER BY sequence`)
	if err != nil {
		return err
	}
	var packetDates []string
	for rows.Next() {
		var date string
		var observation bool
		if err := rows.Scan(&date, &observation); err != nil {
			rows.Close()
			return err
		}
		if observation {
			u.PendingObservationPackets++
			continue
		}
		u.PendingPackets++
		packetDates = append(packetDates, date)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	u.PendingPacketDates = boundedDates(unique(packetDates), limit)
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM sleep_rollout_batches b
		JOIN health_records h ON h.id=b.health_record_id WHERE h.processing_status='pending'`).Scan(&u.PendingMixedBatches); err != nil {
		return err
	}
	if u.FailedMixedBatches, err = unresolvedSleepRolloutBatches(ctx, tx); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM health_records WHERE processing_status='pending'`).Scan(&u.PendingHealthRecords); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM sleep_rollout_daily WHERE episode_selection IS NOT NULL`).Scan(&u.RevisionBoundSelections); err != nil {
		return err
	}
	var dirty []string
	if raw, ok, err := settingValue(ctx, tx, cacheMaintenanceSettingKey); err != nil {
		return err
	} else if ok {
		if state, err := decodeCacheMaintenanceState(raw); err == nil {
			for date := range state.Dirty {
				dirty = append(dirty, date)
			}
		}
	}
	u.PendingLegacyDates = boundedDates(dirty, limit)
	return nil
}

func unique(values []string) []string {
	values = slices.Clone(values)
	slices.Sort(values)
	return slices.Compact(values)
}

func decideRevisionBound(ctx context.Context, tx pgx.Tx, report *SleepRolloutEligibility, tenant uuid.UUID, projection *sleepGoProjection, limit int) error {
	audit, err := auditRevisionBoundSleepRollout(ctx, tx,
		SleepRolloutAudit{From: projection.From, Through: projection.Through, Dates: []SleepRolloutAuditDay{}}, tenant, projection)
	if err != nil {
		return err
	}
	report.Audit = auditSummary("revision-bound", audit)
	var verified, unowned, retained, missing []string
	for _, day := range audit.Dates {
		switch {
		case day.Sleep == "unowned":
			unowned = append(unowned, day.Date)
		case day.Result == "verified_generation":
			verified = append(verified, day.Date)
		case day.Result == "retained_unknown":
			retained = append(retained, day.Date)
		case day.Result == "missing_generation":
			missing = append(missing, day.Date)
		}
	}
	report.Dates.Verified, report.Dates.Unowned = boundedDates(verified, limit), boundedDates(unowned, limit)
	report.Dates.RetainedUnknown, report.Dates.MissingResult = boundedDates(retained, limit), boundedDates(missing, limit)
	report.Dates.Pending = report.Unfinished.PendingPacketDates
	if !audit.ProjectionReady {
		report.Decision.Reasons = append(report.Decision.Reasons, fmt.Sprintf(
			"projection not ready: %d owned date(s) in the window miss a result generation", audit.MissingResults))
	}
	if audit.VerifiedProjectionDates == 0 {
		report.Decision.Reasons = append(report.Decision.Reasons, fmt.Sprintf(
			"no verified projection dates (%d unowned, %d retained-unknown of %d expected)",
			audit.UnownedDates, len(retained), audit.ExpectedDates))
	}
	if audit.PendingCandidates > 0 {
		report.Decision.Notes = append(report.Decision.Notes, fmt.Sprintf(
			"%d unfinished candidate packet(s) touch the window; they change the audit evidence but do not block the revision-bound predicate", audit.PendingCandidates))
	}
	if report.Decision.Reasons == nil || len(report.Decision.Reasons) == 0 {
		if !audit.RevisionBoundServable() {
			report.Decision.Reasons = append(report.Decision.Reasons, "revision-bound predicate not satisfied")
		}
	}
	return nil
}

func decideLegacy(ctx context.Context, tx pgx.Tx, unit *DB, report *SleepRolloutEligibility, tenant uuid.UUID, limit int) error {
	window := report.PreparationWindow
	if window == nil || window.From == "" {
		report.Decision.Reasons = append(report.Decision.Reasons, "no sleep_rollout_preparation_window setting: legacy preparation has no start date")
		return nil
	}
	if _, err := time.Parse(time.DateOnly, window.From); err != nil || window.From > report.Today {
		report.Decision.Reasons = append(report.Decision.Reasons, "preparation window start is invalid or after the tenant's today")
		return nil
	}
	if window.Through != report.Today {
		report.Decision.Notes = append(report.Decision.Notes, fmt.Sprintf(
			"stored preparation window ends %s; the switch audit must end at the tenant's today (%s) and is evaluated that way", window.Through, report.Today))
	}
	audit, err := auditSleepRolloutInTransaction(ctx, tx, tenant, window.From, report.Today)
	if err != nil {
		return err
	}
	report.Audit = auditSummary("legacy", audit)
	var verified, unowned, missing, mismatched []string
	for _, day := range audit.Dates {
		switch {
		case day.Sleep == "unowned":
			unowned = append(unowned, day.Date)
		case day.Result == "match":
			verified = append(verified, day.Date)
		case day.Result == "missing":
			missing = append(missing, day.Date)
		case day.Result == "mismatch":
			mismatched = append(mismatched, day.Date)
		}
	}
	report.Dates.Verified, report.Dates.Unowned = boundedDates(verified, limit), boundedDates(unowned, limit)
	report.Dates.MissingResult, report.Dates.Mismatched = boundedDates(missing, limit), boundedDates(mismatched, limit)
	report.Dates.RetainedUnknown = boundedDates(nil, limit)
	report.Dates.Pending = boundedDates(append(slices.Clone(report.Unfinished.PendingPacketDates.Dates), report.Unfinished.PendingLegacyDates.Dates...), limit)
	reason := func(format string, args ...any) {
		report.Decision.Reasons = append(report.Decision.Reasons, fmt.Sprintf(format, args...))
	}
	if audit.ExpectedDates == 0 {
		reason("no expected dates in the audit range")
	}
	if audit.MatchedDates != audit.ExpectedDates {
		reason("%d of %d expected dates are not matched (%d missing result, %d mismatched)",
			audit.ExpectedDates-audit.MatchedDates, audit.ExpectedDates, audit.MissingResults, audit.MismatchedResults)
	}
	if audit.UnownedDates != 0 {
		reason("%d unowned date(s): no prepared sleep ownership", audit.UnownedDates)
	}
	if audit.PendingMixedBatches != 0 || audit.FailedMixedBatches != 0 {
		reason("unfinished mixed batches: %d pending, %d failed", audit.PendingMixedBatches, audit.FailedMixedBatches)
	}
	if audit.PendingCandidates != 0 {
		reason("%d unfinished candidate packet(s) (%d of them early observations)", audit.PendingCandidates, report.Unfinished.PendingObservationPackets)
	}
	if report.Unfinished.PendingHealthRecords != 0 {
		reason("%d accepted ordinary upload(s) not yet processed", report.Unfinished.PendingHealthRecords)
	}
	if report.Unfinished.PendingLegacyDates.Count != 0 {
		reason("%d legacy calculation date(s) pending", report.Unfinished.PendingLegacyDates.Count)
	}
	if report.Unfinished.RevisionBoundSelections != 0 {
		reason("%d revision-bound selection date(s) exist and need a configured projection", report.Unfinished.RevisionBoundSelections)
	}
	if len(report.Decision.Reasons) == 0 && !audit.LegacyPreparationComplete() {
		reason("legacy preparation predicate not satisfied")
	}
	return nil
}

func auditSummary(kind string, a SleepRolloutAudit) *SleepRolloutEligibilityAudit {
	return &SleepRolloutEligibilityAudit{Kind: kind, From: a.From, Through: a.Through, Evidence: a.Evidence,
		ExpectedDates: a.ExpectedDates, MatchedDates: a.MatchedDates, UnownedDates: a.UnownedDates,
		MissingResults: a.MissingResults, MismatchedResults: a.MismatchedResults, PendingCandidates: a.PendingCandidates,
		ProjectionReady: a.ProjectionReady, VerifiedProjectionDates: a.VerifiedProjectionDates}
}
