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
// production audit, loaders and gate predicates; it only composes their results.
//
// Output hygiene: only strictly parsed dates, counts, normalized modes,
// fixed-text reasons, hex evidence and SQLSTATE/category error text are emitted.

const (
	DefaultSleepRolloutEligibilityListLimit = 31
	DefaultSleepRolloutEvidenceTimeout      = 120 * time.Second

	SleepRolloutPathLegacySwitch  = "legacy-switch"
	SleepRolloutPathRevisionBound = "revision-bound"
	SleepRolloutPathNone          = "none"

	SleepSwitchEligible        = "eligible"
	SleepSwitchUnverifiedFlags = "unverified_flags"
	SleepSwitchBlocked         = "blocked"
	SleepSwitchIncomplete      = "incomplete"
	SleepSwitchSimulation      = "simulation"
)

// ErrSleepRolloutIdentityUnverified means a registry-listed schema has no
// readable, complete identity marker, so nothing in it can be attributed to
// the registry profile.
var ErrSleepRolloutIdentityUnverified = errors.New("tenant identity could not be established")

// ErrSleepRolloutTenantMismatch means a schema's identity marker is not the
// tenant the registry lists for it.
var ErrSleepRolloutTenantMismatch = errors.New("tenant identity does not match the registry")

// SleepRolloutEligibilityDates is a deduplicated list: Count is the full
// number, Dates the most recent N ascending.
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

type SleepRolloutEligibilityWindow struct {
	From    string `json:"from"`
	Through string `json:"through"`
}

type SleepRolloutEligibilityFlags struct {
	SleepV2      bool `json:"HEALTH_SLEEP_V2_ENABLED"`
	GoProjection bool `json:"HEALTH_SLEEP_GO_PROJECTION_ENABLED"`
	Serve        bool `json:"HEALTH_SLEEP_SERVE_ENABLED"`
}

type SleepRolloutEligibilityDateSets struct {
	Verified        SleepRolloutEligibilityDates `json:"verified"`
	Unowned         SleepRolloutEligibilityDates `json:"unowned"`
	RetainedUnknown SleepRolloutEligibilityDates `json:"retained_unknown"`
	Pending         SleepRolloutEligibilityDates `json:"pending"` // per-path semantics
	MissingResult   SleepRolloutEligibilityDates `json:"missing_result"`
	Mismatched      SleepRolloutEligibilityDates `json:"mismatched"`
}

// SleepRolloutEligibilityBacklog is tenant-wide, independent of the path.
type SleepRolloutEligibilityBacklog struct {
	PendingCandidatePackets   SleepRolloutEligibilityDates `json:"pending_candidate_packet_dates"`
	PendingObservationPackets SleepRolloutEligibilityDates `json:"pending_observation_packet_dates"`
	PendingMixedBatches       int                          `json:"pending_mixed_batches"`
	FailedMixedBatches        int                          `json:"failed_mixed_batches"`
	PendingLegacyDates        SleepRolloutEligibilityDates `json:"pending_legacy_dates"`
	PendingHealthRecords      int                          `json:"pending_health_records"`
	RevisionBoundSelections   int                          `json:"revision_bound_selection_dates"`
}

type SleepRolloutEligibilityAudit struct {
	Kind                    string `json:"kind"`
	From                    string `json:"from"`
	Through                 string `json:"through"`
	Evidence                string `json:"evidence,omitempty"`
	ExpectedDates           int    `json:"expected_dates"`
	MatchedDates            int    `json:"matched_dates"`
	UnownedDates            int    `json:"unowned_dates"`
	MissingResults          int    `json:"missing_results"`
	MismatchedResults       int    `json:"mismatched_results"`
	PendingCandidates       int    `json:"pending_candidates"`
	ProjectionReady         bool   `json:"projection_ready"`
	VerifiedProjectionDates int    `json:"verified_projection_dates"`
}

// SleepRolloutDataReadiness says what the stored data supports, independent
// of the process environment that will run the switch.
type SleepRolloutDataReadiness struct {
	Path    string   `json:"path"`
	Reasons []string `json:"reasons"`
	Notes   []string `json:"notes,omitempty"`
}

// SleepRolloutSwitchEligibility applies the writer's flag and path selection.
type SleepRolloutSwitchEligibility struct {
	Status        string                        `json:"status"`
	Path          string                        `json:"path,omitempty"`
	RequiredFlags []string                      `json:"required_flags,omitempty"`
	AssumedFlags  *SleepRolloutEligibilityFlags `json:"assumed_flags,omitempty"`
	Reasons       []string                      `json:"reasons,omitempty"`
}

type SleepRolloutEligibility struct {
	Today                     string                             `json:"today"`
	Timezone                  string                             `json:"timezone"`
	Simulation                bool                               `json:"simulation"`
	Mode                      string                             `json:"rollout_mode"`
	Publication               SleepRolloutEligibilityPublication `json:"publication"`
	Projection                SleepRolloutEligibilityProjection  `json:"sleep_go_projection"`
	PreparationWindow         *SleepRolloutEligibilityWindow     `json:"preparation_window,omitempty"`
	DurationComparisonEnabled bool                               `json:"sleep_duration_comparison_enabled"`
	Audit                     *SleepRolloutEligibilityAudit      `json:"audit,omitempty"`
	AuditSkipped              string                             `json:"audit_skipped,omitempty"`
	Incomplete                string                             `json:"incomplete,omitempty"`
	Dates                     SleepRolloutEligibilityDateSets    `json:"dates"`
	TenantBacklog             SleepRolloutEligibilityBacklog     `json:"tenant_backlog"`
	DataReadiness             SleepRolloutDataReadiness          `json:"data_readiness"`
	// LegacyAlternative is evaluated when no flags are assumed and the
	// revision-bound path is not ready: with the projection flag off the
	// writer takes the legacy path instead.
	LegacyAlternative *SleepRolloutDataReadiness    `json:"legacy_alternative,omitempty"`
	SwitchEligibility SleepRolloutSwitchEligibility `json:"switch_eligibility"`
}

type SleepRolloutEligibilityOptions struct {
	// Simulate (or a non-zero Now) marks the report a simulation using Now as
	// the clock, even when Now is the zero instant. Live reports take the
	// tenant-local date from the clock at audit time.
	Simulate  bool
	Now       time.Time
	ListLimit int
	// AssumeFlags are the flags the switch process would run with. Nil leaves
	// switch eligibility unverified.
	AssumeFlags *SleepRolloutFlags
	// WithEvidence computes the legacy tuple fingerprint the switch compares.
	WithEvidence    bool
	EvidenceTimeout time.Duration
	// FullAudit runs the per-day audit even when cheap blockers already decide.
	FullAudit bool
	// Registry carries the expected identity for --all.
	Registry *RegistryTenant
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
// (registry listing). Both an admin and a restricted tenant login work. dsn may
// be empty when libpq environment variables carry the connection.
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
		return nil, fmt.Errorf("database connection failed (%s)", SafeSleepRolloutReportError(err))
	}
	return &SleepRolloutReportDB{pool: pool}, nil
}

func (d *SleepRolloutReportDB) Close() { d.pool.Close() }

// RegistryTenant is one active health_registry.users row.
type RegistryTenant struct {
	Profile, Schema  string
	TenantID         uuid.UUID // Nil when the registry has none
	IsolationReady   bool
	ContractVersion  int
	ContractChecksum string
}

// ListRegistryTenants reads active profiles from the registry, read-only.
func (d *SleepRolloutReportDB) ListRegistryTenants(ctx context.Context) ([]RegistryTenant, error) {
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	rows, err := tx.Query(ctx, `SELECT username,schema_name,tenant_id,db_isolation_ready,schema_contract_version,schema_contract_checksum
		FROM health_registry.users WHERE provisioning_state='active' ORDER BY created_at ASC,schema_name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RegistryTenant
	for rows.Next() {
		var t RegistryTenant
		var id *uuid.UUID
		var version *int
		var checksum *string
		if err := rows.Scan(&t.Profile, &t.Schema, &id, &t.IsolationReady, &version, &checksum); err != nil {
			return nil, err
		}
		if id != nil {
			t.TenantID = *id
		}
		if version != nil {
			t.ContractVersion = *version
		}
		if checksum != nil {
			t.ContractChecksum = *checksum
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SafeSleepRolloutReportError maps an error to an allowlisted category or
// SQLSTATE. Server or stored text is never echoed.
func SafeSleepRolloutReportError(err error) string {
	var pgErr *pgconn.PgError
	var contract *SchemaContractMismatchError
	switch {
	case errors.As(err, &pgErr):
		return "database error SQLSTATE " + pgErr.Code
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, ErrSleepRolloutTenantMismatch):
		return ErrSleepRolloutTenantMismatch.Error()
	case errors.Is(err, ErrSleepRolloutIdentityUnverified):
		return ErrSleepRolloutIdentityUnverified.Error()
	case errors.Is(err, ErrSleepRolloutDisabled):
		return "sleep rollout is disabled"
	case errors.As(err, &contract):
		return "tenant schema contract mismatch"
	default:
		return "internal error (details withheld)"
	}
}

func strictDate(s string) (string, bool) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil || t.Format(time.DateOnly) != s {
		return "", false
	}
	return s, true
}

func normalizeSleepRolloutMode(mode string) string {
	switch mode {
	case "off", "prepare", "serve":
		return mode
	}
	return "unknown"
}

// boundedDates deduplicates the full set, then counts and truncates once.
func boundedDates(dates []string, limit int) SleepRolloutEligibilityDates {
	dates = unique(dates)
	out := SleepRolloutEligibilityDates{Count: len(dates), Dates: []string{}}
	if limit > 0 && len(dates) > limit {
		dates = dates[len(dates)-limit:]
		out.Truncated = true
	}
	out.Dates = append(out.Dates, dates...)
	return out
}

func unique(values []string) []string {
	values = slices.Clone(values)
	slices.Sort(values)
	return slices.Compact(values)
}

func settingValue(ctx context.Context, tx pgx.Tx, key string) (string, bool, error) {
	var value string
	err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, key).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

type unfinishedWork struct {
	packetDates, observationDates, dirtyDates []string
	packets, observations                     int
}

// SleepRolloutEligibility reports which transition path, if any, the tenant
// behind this pool is eligible for. One REPEATABLE READ read-only snapshot is
// used throughout and is always rolled back.
func (d *SleepRolloutReportDB) SleepRolloutEligibility(ctx context.Context, opts SleepRolloutEligibilityOptions) (SleepRolloutEligibility, error) {
	var report SleepRolloutEligibility
	report.DataReadiness.Reasons = []string{}
	if opts.ListLimit == 0 {
		opts.ListLimit = DefaultSleepRolloutEligibilityListLimit
	}
	if opts.EvidenceTimeout <= 0 {
		opts.EvidenceTimeout = DefaultSleepRolloutEvidenceTimeout
	}
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return report, err
	}
	defer tx.Rollback(context.Background())
	none := func(reason string) {
		report.DataReadiness.Reasons = append(report.DataReadiness.Reasons, reason)
	}

	// Identity first: with a registry binding, nothing is read from a schema
	// whose marker cannot be established or does not match.
	identity, identityErr := readIdentityInSavepoint(ctx, tx)
	var markerMismatch *SchemaContractMismatchError
	if identityErr != nil && !errors.As(identityErr, &markerMismatch) {
		return report, identityErr
	}
	if reg := opts.Registry; reg != nil {
		if identityErr != nil || identity.TenantID == uuid.Nil {
			return report, ErrSleepRolloutIdentityUnverified
		}
		if reg.TenantID == uuid.Nil || identity.TenantID != reg.TenantID {
			return report, ErrSleepRolloutTenantMismatch
		}
	}
	loc, err := reportLocation(ctx, tx)
	if err != nil {
		return report, err
	}
	report.Timezone = loc.String()
	now := time.Now()
	if opts.Simulate || !opts.Now.IsZero() {
		now, report.Simulation = opts.Now, true
	}
	report.Today = now.In(loc).Format(time.DateOnly)

	mode, modePresent, err := settingValue(ctx, tx, SleepRolloutModeSetting)
	if err != nil {
		return report, err
	}
	report.Mode = "unset"
	if modePresent {
		report.Mode = normalizeSleepRolloutMode(mode)
	}
	comparison, _, err := settingValue(ctx, tx, sleepComparisonSetting)
	if err != nil {
		return report, err
	}
	report.DurationComparisonEnabled = comparison == "true"
	var windowMalformed bool
	if raw, ok, err := settingValue(ctx, tx, sleepRolloutPreparationWindowSetting); err != nil {
		return report, err
	} else if ok {
		var window sleepRolloutWindow
		var from, through string
		var fromOK, throughOK bool
		if json.Unmarshal([]byte(raw), &window) == nil {
			from, fromOK = strictDate(window.From)
			through, throughOK = strictDate(window.Through)
		}
		if fromOK && throughOK {
			report.PreparationWindow = &SleepRolloutEligibilityWindow{From: from, Through: through}
		} else {
			windowMalformed = true
		}
	}

	contractOK := identityErr == nil && identity.TenantID != uuid.Nil &&
		identity.SchemaContractVersion == SchemaContractVersion && identity.SchemaContractChecksum == SchemaContractChecksum()
	registryReasons := []string{}
	if reg := opts.Registry; reg != nil {
		if !reg.IsolationReady {
			registryReasons = append(registryReasons, "registry row is active but db_isolation_ready is false")
		}
		if reg.ContractVersion != SchemaContractVersion || reg.ContractChecksum != SchemaContractChecksum() {
			registryReasons = append(registryReasons, "registry schema contract does not match this build")
		}
	}

	publication, publicationErr := readSleepRolloutPublication(ctx, tx)
	if publicationErr != nil {
		report.Publication.Problem = "publication unreadable or disagrees with the rollout mode"
	}
	if publication != nil {
		pub := SleepRolloutEligibilityPublication{Present: true, Active: publication.Active, RevisionBound: publication.Projection != nil}
		from, fromOK := strictDate(publication.From)
		through, throughOK := strictDate(publication.Through)
		if fromOK && throughOK {
			pub.From, pub.Through = from, through
		} else {
			pub.Problem = "publication window is malformed"
		}
		report.Publication = pub
	}

	// Projection: the publication's own, else the prepare-mode setting. The
	// loader is independent of the process flags.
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
		if err := validateSleepGoProjection(projection); err != nil {
			// Same validator as the prepare-setting loader, before any audit.
			projection = nil
			report.Projection.Problem = "stored publication projection fails the window/source validation"
		}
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
		from, fromOK := strictDate(projection.From)
		through, throughOK := strictDate(projection.Through)
		if fromOK && throughOK {
			report.Projection.Valid = true
			report.Projection.From, report.Projection.Through = from, through
			report.Projection.Sources = len(projection.Sources)
			report.Projection.Dates = inclusiveDays(from, through)
		} else {
			projection = nil
			report.Projection.Problem = "projection window is malformed"
		}
	}
	if projectionSet && mode != "prepare" && publication == nil {
		report.DataReadiness.Notes = append(report.DataReadiness.Notes, "sleep_go_projection setting is ignored while the rollout mode is not prepare")
	}

	// The path the writer would take. With assumed flags it follows
	// SleepRolloutFlags.ActivationPath; otherwise a configured projection is
	// the primary candidate.
	projectionConfigured := projection != nil || report.Projection.Problem != ""
	path := SleepRolloutPathLegacySwitch
	if projectionConfigured {
		path = SleepRolloutPathRevisionBound
	}
	flagsDecidePath := false
	if opts.AssumeFlags != nil {
		if chosen := opts.AssumeFlags.ActivationPath(projectionConfigured); chosen != "" {
			path, flagsDecidePath = chosen, true
		}
	}
	// With the projection flag assumed off the writer never loads the
	// projection setting, so an invalid setting does not matter.
	ignoreProjectionProblem := flagsDecidePath && path == SleepRolloutPathLegacySwitch && publicationProjection(publication) == nil

	var work unfinishedWork
	if contractOK {
		work, err = collectUnfinishedSleepRolloutWork(ctx, tx, &report, opts.ListLimit)
		if err != nil {
			return report, err
		}
	}

	switch {
	case identityErr != nil:
		none("tenant identity marker is missing or unreadable")
	case !contractOK:
		none("tenant identity or schema contract does not match this build")
	case len(registryReasons) > 0:
		for _, r := range registryReasons {
			none(r)
		}
	case publicationErr != nil:
		none(report.Publication.Problem)
	case !modePresent:
		none("rollout mode is unset (no sleep_rollout_mode setting); preparation never started")
	case mode == "off":
		none("rollout mode is off; preparation must be enabled first")
	case mode == "serve" && publication != nil && publication.Active:
		none("already serving (publication active); no transition is needed")
	case mode == "serve":
		none("rollout mode is serve but no active publication exists (inconsistent state)")
	case mode != "prepare":
		none("rollout mode has an unrecognized value")
	case projection == nil && report.Projection.Problem != "" && !ignoreProjectionProblem:
		none(report.Projection.Problem)
	case path == SleepRolloutPathRevisionBound && projection != nil:
		if err := decideRevisionBound(ctx, tx, &report, identity.TenantID, projection, opts.ListLimit); err != nil {
			return report, err
		}
	default:
		if err := decideLegacy(ctx, tx, &report, identity.TenantID, work, windowMalformed, publicationProjection(publication) != nil, opts); err != nil {
			return report, err
		}
	}
	if len(report.DataReadiness.Reasons) == 0 {
		switch {
		case report.Audit != nil && report.Audit.Kind == "revision-bound":
			report.DataReadiness.Path = SleepRolloutPathRevisionBound
		case report.Audit != nil && report.Audit.Kind == "legacy":
			report.DataReadiness.Path = SleepRolloutPathLegacySwitch
		}
	}
	if report.DataReadiness.Path == "" {
		report.DataReadiness.Path = SleepRolloutPathNone
	}
	if opts.AssumeFlags == nil && projectionConfigured && path == SleepRolloutPathRevisionBound {
		reached := contractOK && identityErr == nil && publicationErr == nil && len(registryReasons) == 0 && mode == "prepare"
		if len(report.DataReadiness.Reasons) > 0 && reached {
			// What the legacy path actually requires, evaluated on a scratch copy.
			alt := SleepRolloutEligibility{Today: report.Today, PreparationWindow: report.PreparationWindow, TenantBacklog: report.TenantBacklog}
			altOpts := opts
			altOpts.WithEvidence = false
			if err := decideLegacy(ctx, tx, &alt, identity.TenantID, work, windowMalformed, publicationProjection(publication) != nil, altOpts); err != nil {
				return report, err
			}
			report.LegacyAlternative = &SleepRolloutDataReadiness{Path: SleepRolloutPathLegacySwitch, Reasons: append([]string{}, alt.DataReadiness.Reasons...)}
		}
		if report.LegacyAlternative == nil {
			report.DataReadiness.Notes = append(report.DataReadiness.Notes,
				"with the projection flag off the switch would take the legacy path instead; pass --assume-flags to evaluate it")
		}
	}
	report.SwitchEligibility = decideSwitch(report, projectionConfigured, opts)
	return report, nil
}

// readIdentityInSavepoint keeps a missing marker table (an error inside the
// snapshot) from aborting the rest of the report.
func readIdentityInSavepoint(ctx context.Context, tx pgx.Tx) (TenantIdentity, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return TenantIdentity{}, err
	}
	identity, readErr := ReadTenantIdentityMarker(ctx, sp, "")
	if readErr != nil {
		if rbErr := sp.Rollback(ctx); rbErr != nil {
			return identity, rbErr
		}
		return identity, readErr
	}
	return identity, sp.Commit(ctx)
}

func publicationProjection(p *SleepRolloutPublication) *sleepGoProjection {
	if p == nil {
		return nil
	}
	return p.Projection
}

// reportLocation resolves the tenant timezone like DB.reportTZLocation (the
// tenant timezone setting, else REPORT_TZ, else UTC) but returns read errors
// instead of logging them and silently falling back to UTC.
func reportLocation(ctx context.Context, tx pgx.Tx) (*time.Location, error) {
	tz, ok, err := settingValue(ctx, tx, "timezone")
	if err != nil {
		return nil, err
	}
	if !ok || tz == "" {
		tz = os.Getenv("REPORT_TZ")
	}
	if tz == "" {
		return time.UTC, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil || loc == nil {
		return time.UTC, nil
	}
	return loc, nil
}

func inclusiveDays(from, through string) int {
	first, firstErr := time.Parse(time.DateOnly, from)
	last, lastErr := time.Parse(time.DateOnly, through)
	if firstErr != nil || lastErr != nil || last.Before(first) {
		return 0
	}
	return int(last.Sub(first).Hours()/24) + 1
}

// describeSleepProjectionProblem explains a loader refusal with counts and
// fixed text only.
func describeSleepProjectionProblem(raw string, loadErr error) string {
	var p sleepGoProjection
	if json.Unmarshal([]byte(raw), &p) == nil {
		dates := 0
		if from, ok := strictDate(p.From); ok {
			if through, ok := strictDate(p.Through); ok {
				dates = inclusiveDays(from, through)
			}
		}
		if dates == 0 || dates > 14 || len(p.Sources) == 0 || len(p.Sources) > 16 {
			return fmt.Sprintf("projection window or source set rejected: %d dates (allowed 1-14), %d sources (allowed 1-16)", dates, len(p.Sources))
		}
	} else {
		return "projection setting is not valid JSON"
	}
	return "projection rejected by the loader (" + SafeSleepRolloutReportError(loadErr) + ")"
}

func requiredFlags(path string) []string {
	switch path {
	case SleepRolloutPathLegacySwitch:
		return []string{"HEALTH_SLEEP_V2_ENABLED", "HEALTH_SLEEP_SERVE_ENABLED"}
	case SleepRolloutPathRevisionBound:
		return []string{"HEALTH_SLEEP_V2_ENABLED", "HEALTH_SLEEP_GO_PROJECTION_ENABLED", "HEALTH_SLEEP_SERVE_ENABLED"}
	}
	return nil
}

// decideSwitch runs the writer's own flag and path selection
// (SleepRolloutFlags.ActivationPath) against the data decision.
func decideSwitch(report SleepRolloutEligibility, projectionConfigured bool, opts SleepRolloutEligibilityOptions) SleepRolloutSwitchEligibility {
	out := SleepRolloutSwitchEligibility{Path: report.DataReadiness.Path}
	data := report.DataReadiness.Path
	switch {
	case report.Simulation:
		out.Status = SleepSwitchSimulation
		out.Reasons = []string{"--as-of was used: the tenant date is simulated and no switch decision is made"}
	case data == SleepRolloutPathNone && opts.AssumeFlags == nil && report.LegacyAlternative != nil && len(report.LegacyAlternative.Reasons) == 0:
		// The legacy path's own requirements are met; only the projection flag
		// decides whether the switch takes it.
		out.Status, out.Path = SleepSwitchUnverifiedFlags, SleepRolloutPathLegacySwitch
		out.RequiredFlags = requiredFlags(SleepRolloutPathLegacySwitch)
		out.Reasons = []string{"revision-bound data is not ready, but the legacy path is ready: it applies only with the projection flag off; pass --assume-flags V2,SERVE to confirm"}
	case data == SleepRolloutPathNone:
		out.Status, out.Path = SleepSwitchBlocked, ""
		out.Reasons = []string{"data is not ready for any path"}
	case report.Incomplete != "":
		out.Status = SleepSwitchIncomplete
		out.Reasons = []string{"the report is incomplete: " + report.Incomplete}
	case opts.AssumeFlags == nil:
		out.Status = SleepSwitchUnverifiedFlags
		out.RequiredFlags = requiredFlags(data)
		out.Reasons = []string{"the switch process flags were not provided; pass --assume-flags to evaluate them"}
	default:
		flags := *opts.AssumeFlags
		out.AssumedFlags = &SleepRolloutEligibilityFlags{SleepV2: flags.SleepV2, GoProjection: flags.GoProjection, Serve: flags.Serve}
		writerPath := flags.ActivationPath(projectionConfigured)
		switch {
		case writerPath == "":
			out.Status = SleepSwitchBlocked
			out.Reasons = []string{"with these flags the switch is rejected before it starts (serve switch disabled)"}
		case writerPath != data:
			out.Status = SleepSwitchBlocked
			out.Reasons = []string{fmt.Sprintf("with these flags the switch takes the %s path but the data is ready for %s", writerPath, data)}
		default:
			out.Status = SleepSwitchEligible
		}
	}
	if out.Status == SleepSwitchEligible && data == SleepRolloutPathLegacySwitch && report.Audit != nil && report.Audit.Evidence == "" {
		out.Reasons = append(out.Reasons, "run with --evidence to obtain the hash the legacy switch requires")
	}
	return out
}

// collectUnfinishedSleepRolloutWork fills the tenant-wide backlog. The full
// date sets come back for per-path use before any truncation.
func collectUnfinishedSleepRolloutWork(ctx context.Context, tx pgx.Tx, report *SleepRolloutEligibility, limit int) (unfinishedWork, error) {
	var work unfinishedWork
	b := &report.TenantBacklog
	rows, err := tx.Query(ctx, `SELECT wake_date::text,(candidate ? 'observation') FROM sleep_rollout_packets WHERE applied_at IS NULL ORDER BY sequence`)
	if err != nil {
		return work, err
	}
	for rows.Next() {
		var date string
		var observation bool
		if err := rows.Scan(&date, &observation); err != nil {
			rows.Close()
			return work, err
		}
		if observation {
			work.observations++
			work.observationDates = append(work.observationDates, date)
		} else {
			work.packets++
			work.packetDates = append(work.packetDates, date)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return work, err
	}
	b.PendingCandidatePackets = boundedDates(work.packetDates, limit)
	b.PendingObservationPackets = boundedDates(work.observationDates, limit)
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM sleep_rollout_batches b
		JOIN health_records h ON h.id=b.health_record_id WHERE h.processing_status='pending'`).Scan(&b.PendingMixedBatches); err != nil {
		return work, err
	}
	if b.FailedMixedBatches, err = unresolvedSleepRolloutBatches(ctx, tx); err != nil {
		return work, err
	}
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM health_records WHERE processing_status='pending'`).Scan(&b.PendingHealthRecords); err != nil {
		return work, err
	}
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM sleep_rollout_daily WHERE episode_selection IS NOT NULL`).Scan(&b.RevisionBoundSelections); err != nil {
		return work, err
	}
	if raw, ok, err := settingValue(ctx, tx, cacheMaintenanceSettingKey); err != nil {
		return work, err
	} else if ok {
		if state, err := decodeCacheMaintenanceState(raw); err == nil {
			for date := range state.Dirty {
				if clean, ok := strictDate(date); ok {
					work.dirtyDates = append(work.dirtyDates, clean)
				}
			}
		}
	}
	b.PendingLegacyDates = boundedDates(work.dirtyDates, limit)
	return work, nil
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
	// The audit's window semantics: only packets that touch the projection window.
	report.Dates.Pending = boundedDates(audit.pendingDates, limit)
	reasons := &report.DataReadiness.Reasons
	if !audit.ProjectionReady {
		*reasons = append(*reasons, fmt.Sprintf("projection not ready: %d owned date(s) in the window miss a result generation", audit.MissingResults))
	}
	if audit.VerifiedProjectionDates == 0 {
		*reasons = append(*reasons, fmt.Sprintf("no verified projection dates (%d unowned, %d retained-unknown of %d expected)",
			audit.UnownedDates, len(retained), audit.ExpectedDates))
	}
	if audit.PendingCandidates > 0 {
		report.DataReadiness.Notes = append(report.DataReadiness.Notes, fmt.Sprintf(
			"%d unfinished candidate packet(s) touch the window; they change the audit evidence but do not block the revision-bound predicate", audit.PendingCandidates))
	}
	if len(*reasons) == 0 && !audit.RevisionBoundServable() {
		*reasons = append(*reasons, "revision-bound predicate not satisfied")
	}
	return nil
}

func decideLegacy(ctx context.Context, tx pgx.Tx, report *SleepRolloutEligibility, tenant uuid.UUID, work unfinishedWork,
	windowMalformed, publicationHoldsProjection bool, opts SleepRolloutEligibilityOptions) error {
	limit := opts.ListLimit
	reason := func(format string, args ...any) {
		report.DataReadiness.Reasons = append(report.DataReadiness.Reasons, fmt.Sprintf(format, args...))
	}
	if publicationHoldsProjection {
		// The writer's legacy audit follows a stored publication projection into
		// the revision-bound audit, which cannot satisfy the legacy gate.
		reason("a stored revision-bound publication exists; the legacy path cannot be used")
		return nil
	}
	window := report.PreparationWindow
	switch {
	case windowMalformed:
		reason("sleep_rollout_preparation_window is malformed")
		return nil
	case window == nil:
		reason("no sleep_rollout_preparation_window setting: legacy preparation has no start date")
		return nil
	case window.From > report.Today:
		reason("preparation window starts after the tenant's today")
		return nil
	}
	if window.Through != report.Today {
		report.DataReadiness.Notes = append(report.DataReadiness.Notes, fmt.Sprintf(
			"stored preparation window ends %s; the switch audit must end at the tenant's today (%s) and is evaluated that way", window.Through, report.Today))
	}
	b := report.TenantBacklog
	allPackets := work.packets + work.observations
	cheap := func() {
		if b.PendingMixedBatches != 0 || b.FailedMixedBatches != 0 {
			reason("unfinished mixed batches: %d pending, %d failed", b.PendingMixedBatches, b.FailedMixedBatches)
		}
		if allPackets != 0 {
			reason("%d unfinished candidate packet(s) (%d of them early observations)", allPackets, work.observations)
		}
		if b.PendingHealthRecords != 0 {
			reason("%d accepted ordinary upload(s) not yet processed", b.PendingHealthRecords)
		}
		if b.PendingLegacyDates.Count != 0 {
			reason("%d legacy calculation date(s) pending", b.PendingLegacyDates.Count)
		}
		if b.RevisionBoundSelections != 0 {
			reason("%d revision-bound selection date(s) exist and need a configured projection", b.RevisionBoundSelections)
		}
	}
	cheap()
	// Legacy pending dates: unfinished packets (observations included, they
	// block the writer) and legacy dirty dates, deduplicated as one set.
	pending := append(append(slices.Clone(work.packetDates), work.observationDates...), work.dirtyDates...)
	report.Dates.Pending = boundedDates(pending, limit)
	if len(report.DataReadiness.Reasons) > 0 && !opts.FullAudit {
		report.AuditSkipped = "known blockers decide the outcome; use --full-audit for the per-day audit"
		return nil
	}

	audit, err := auditSleepRolloutCore(ctx, tx, tenant, window.From, report.Today, false, true)
	if err != nil {
		return err
	}
	if opts.WithEvidence {
		audit.Evidence, report.Incomplete, err = legacyEvidence(ctx, tx, tenant, window.From, report.Today, opts.EvidenceTimeout)
		if err != nil {
			return err
		}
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
	if len(report.DataReadiness.Reasons) == 0 && !audit.LegacyPreparationComplete() {
		reason("legacy preparation predicate not satisfied")
	}
	return nil
}

// legacyEvidence computes the switch fingerprint inside a savepoint with
// statement and lock timeouts; a timeout leaves the report incomplete instead
// of failing it.
// computeSleepRolloutEvidence is replaceable in tests to exercise deadline handling.
var computeSleepRolloutEvidence = sleepRolloutEvidence

func legacyEvidence(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, from, through string, timeout time.Duration) (string, string, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return "", "", err
	}
	ms := timeout.Milliseconds()
	for _, setting := range []string{"statement_timeout", "lock_timeout"} {
		if _, err := sp.Exec(ctx, fmt.Sprintf("SET LOCAL %s = %d", setting, ms)); err != nil {
			_ = sp.Rollback(ctx)
			return "", "", err
		}
	}
	// The Go deadline bounds the whole fingerprint; the SQL timeouts bound each
	// statement. Either one leaves the completed audit marked incomplete.
	evidenceCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	evidence, err := computeSleepRolloutEvidence(evidenceCtx, sp, tenant, from, through)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			// The connection may be unusable after a client-side deadline; the
			// audit is already in memory and nothing else reads this snapshot.
			_ = sp.Rollback(context.Background())
			return "", "evidence fingerprint timed out", nil
		}
		if errors.As(err, &pgErr) && (pgErr.Code == "57014" || pgErr.Code == "55P03") {
			if rbErr := sp.Rollback(ctx); rbErr != nil {
				return "", "", rbErr
			}
			return "", "evidence fingerprint timed out", nil
		}
		_ = sp.Rollback(ctx)
		return "", "", err
	}
	return evidence, "", sp.Commit(ctx)
}

func auditSummary(kind string, a SleepRolloutAudit) *SleepRolloutEligibilityAudit {
	return &SleepRolloutEligibilityAudit{Kind: kind, From: a.From, Through: a.Through, Evidence: a.Evidence,
		ExpectedDates: a.ExpectedDates, MatchedDates: a.MatchedDates, UnownedDates: a.UnownedDates,
		MissingResults: a.MissingResults, MismatchedResults: a.MismatchedResults, PendingCandidates: a.PendingCandidates,
		ProjectionReady: a.ProjectionReady, VerifiedProjectionDates: a.VerifiedProjectionDates}
}
