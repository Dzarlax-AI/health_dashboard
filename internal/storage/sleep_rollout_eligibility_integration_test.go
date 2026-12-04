package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"health-receiver/internal/testdb"
)

type eligibilityFixture struct {
	t      *testing.T
	admin  *pgxpool.Pool
	dsn    string
	schema string
	tenant uuid.UUID
	report *SleepRolloutReportDB
	now    time.Time
}

func newEligibilityFixture(t *testing.T) *eligibilityFixture {
	t.Helper()
	dsn := testdb.DSN(t)
	ctx := context.Background()
	bootstrap, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bootstrap.Close)
	schema := testdb.SchemaName("sleep_elig")
	if err := testdb.CreateSchema(ctx, bootstrap, schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testdb.DropSchema(context.Background(), bootstrap, schema) })
	pool, err := testdb.NewPool(ctx, dsn, schema)
	if err != nil {
		t.Fatal(err)
	}
	db := NewFromPool(pool)
	t.Cleanup(db.Close)
	if err := db.EnsureAllTables(); err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateSchemaContract(); err != nil {
		t.Fatal(err)
	}
	_, _ = pool.Exec(ctx, "DROP TABLE IF EXISTS __tenant_identity")
	tenant := uuid.New()
	if err := db.EnsureTenantIdentity(ctx, tenant, uuid.New()); err != nil {
		t.Fatal(err)
	}
	report, err := OpenSleepRolloutReportDB(ctx, dsn, schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(report.Close)
	return &eligibilityFixture{t: t, admin: pool, dsn: dsn, schema: schema, tenant: tenant, report: report, now: time.Now().UTC()}
}

func (f *eligibilityFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.admin.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f *eligibilityFixture) setting(key, value string) {
	f.exec(`INSERT INTO settings(key,value) VALUES ($1,$2) ON CONFLICT (key) DO UPDATE SET value=excluded.value`, key, value)
}

func (f *eligibilityFixture) day(offset int) string {
	return f.now.AddDate(0, 0, offset).Format(time.DateOnly)
}

func (f *eligibilityFixture) projection(from, through int, sources ...string) {
	quoted := make([]string, len(sources))
	for i, s := range sources {
		quoted[i] = fmt.Sprintf("%q", s)
	}
	f.setting(SleepRolloutModeSetting, "prepare")
	f.setting(SleepGoProjectionSetting, fmt.Sprintf(`{"from":%q,"through":%q,"sources":[%s]}`,
		f.day(from), f.day(through), strings.Join(quoted, ",")))
}

// ownedDay inserts a revision-bound owned date; withResult controls the
// prepared result generation.
func (f *eligibilityFixture) ownedDay(offset int, withResult bool) {
	date := f.day(offset)
	f.exec(`INSERT INTO sleep_rollout_daily(wake_date,generation,candidate,revision,sleep_seconds,episode_selection)
		VALUES($1::text::date,1,'["watch","n"]',1,7200,
		'{"go_projection_owned":true,"policy":"source-covered-personal-window-v1","state":"measured",
		"complete_sources":["watch"],"observed_sources":["watch"],"accounted_seconds":7200}')`, date)
	if withResult {
		f.exec(`INSERT INTO sleep_rollout_results(day,generation,readiness,energy) VALUES($1::text::date,1,'{}','{}')`, date)
	}
}

func (f *eligibilityFixture) eligibility() SleepRolloutEligibility {
	f.t.Helper()
	got, err := f.report.SleepRolloutEligibility(context.Background(), SleepRolloutEligibilityOptions{ListLimit: 10})
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

func (f *eligibilityFixture) expect(got SleepRolloutEligibility, path, reasonPart string) {
	f.t.Helper()
	if got.DataReadiness.Path != path {
		f.t.Fatalf("path=%s reasons=%v notes=%v want %s", got.DataReadiness.Path, got.DataReadiness.Reasons, got.DataReadiness.Notes, path)
	}
	if reasonPart != "" && !slices.ContainsFunc(got.DataReadiness.Reasons, func(r string) bool { return strings.Contains(r, reasonPart) }) {
		f.t.Fatalf("reasons %v lack %q", got.DataReadiness.Reasons, reasonPart)
	}
	if path != SleepRolloutPathNone && len(got.DataReadiness.Reasons) != 0 {
		f.t.Fatalf("eligible path has reasons: %v", got.DataReadiness.Reasons)
	}
}

func TestSleepEligibilityModeUnset(t *testing.T) {
	f := newEligibilityFixture(t)
	got := f.eligibility()
	f.expect(got, SleepRolloutPathNone, "unset")
	if got.Mode != "unset" || got.Audit != nil {
		t.Fatalf("unexpected report: %+v", got)
	}
}

func TestSleepEligibilityRevisionBoundEligible(t *testing.T) {
	f := newEligibilityFixture(t)
	f.projection(-2, 0, "watch")
	for offset := -2; offset <= 0; offset++ {
		f.ownedDay(offset, true)
	}
	got := f.eligibility()
	f.expect(got, SleepRolloutPathRevisionBound, "")
	if got.Audit.VerifiedProjectionDates != 3 || !got.Audit.ProjectionReady || got.Dates.Verified.Count != 3 ||
		got.Projection.Dates != 3 || got.Projection.Sources != 1 || got.Projection.Origin != "setting" {
		t.Fatalf("unexpected report: %+v %+v", got.Audit, got.Projection)
	}
}

func TestSleepEligibilityRevisionBoundNoneUnowned(t *testing.T) {
	f := newEligibilityFixture(t)
	f.projection(-2, 0, "watch")
	got := f.eligibility()
	f.expect(got, SleepRolloutPathNone, "no verified projection dates")
	if got.Dates.Unowned.Count != 3 || got.Dates.Verified.Count != 0 {
		t.Fatalf("unowned=%+v verified=%+v", got.Dates.Unowned, got.Dates.Verified)
	}
}

func TestSleepEligibilityRevisionBoundNoneMissingResultAndRetained(t *testing.T) {
	f := newEligibilityFixture(t)
	f.projection(-2, 0, "watch")
	f.ownedDay(-2, true)
	f.ownedDay(-1, false) // owned date without a result generation
	got := f.eligibility()
	f.expect(got, SleepRolloutPathNone, "projection not ready")
	if got.Dates.MissingResult.Count != 1 || got.Dates.Verified.Count != 1 || got.Dates.Unowned.Count != 1 {
		t.Fatalf("dates: %+v", got.Dates)
	}
	// Owned and current but not admitted by the projection sources: retained-unknown.
	f.exec(`INSERT INTO sleep_rollout_results(day,generation,readiness,energy) VALUES($1::text::date,1,'{}','{}')`, f.day(-1))
	f.exec(`UPDATE sleep_rollout_daily SET episode_selection=jsonb_set(episode_selection,'{state}','"unknown"') WHERE wake_date=$1::text::date`, f.day(-1))
	got = f.eligibility()
	if got.Dates.RetainedUnknown.Count != 1 || got.Dates.MissingResult.Count != 0 {
		t.Fatalf("dates: %+v", got.Dates)
	}
}

func TestSleepEligibilityNoneProjectionTooWide(t *testing.T) {
	f := newEligibilityFixture(t)
	f.projection(-14, 0, "watch") // 15 dates
	got := f.eligibility()
	f.expect(got, SleepRolloutPathNone, "15 dates (allowed 1-14)")
	if got.Projection.Valid || got.Audit != nil {
		t.Fatalf("invalid projection must not be audited: %+v", got.Projection)
	}
}

func TestSleepEligibilityNoneTooManySources(t *testing.T) {
	f := newEligibilityFixture(t)
	sources := make([]string, 17)
	for i := range sources {
		sources[i] = fmt.Sprintf("s%02d", i)
	}
	f.projection(-1, 0, sources...)
	f.expect(f.eligibility(), SleepRolloutPathNone, "17 sources (allowed 1-16)")
}

// legacyFixture owns dates [first..0] with plain candidate rows and prepares
// their results through the production rebuild.
func (f *eligibilityFixture) legacy(first int, ownFrom int) {
	f.t.Helper()
	f.setting(SleepRolloutModeSetting, "prepare")
	for offset := ownFrom; offset <= 0; offset++ {
		f.exec(`INSERT INTO sleep_rollout_daily(wake_date,generation,candidate,revision,sleep_seconds)
			VALUES($1::text::date,1,'["watch","n"]',1,25200)`, f.day(offset))
	}
	restricted := &DB{pool: f.admin, sleepRolloutTenant: true}
	if _, err := restricted.RebuildSleepRolloutPreparation(context.Background(), f.tenant, f.day(first), f.day(0)); err != nil {
		f.t.Fatal(err)
	}
}

func TestSleepEligibilityLegacySwitchEligible(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	got := f.eligibility()
	f.expect(got, SleepRolloutPathLegacySwitch, "")
	if got.Audit.Kind != "legacy" || got.Audit.MatchedDates != 3 || got.Dates.Verified.Count != 3 {
		t.Fatalf("unexpected audit: %+v", got.Audit)
	}
}

func TestSleepEligibilityLegacyNoneUnowned(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -1) // first date is not owned
	got := f.eligibility()
	f.expect(got, SleepRolloutPathNone, "unowned")
	if got.Dates.Unowned.Count != 1 || got.Dates.Unowned.Dates[0] != f.day(-2) {
		t.Fatalf("unowned: %+v", got.Dates.Unowned)
	}
}

func TestSleepEligibilityLegacyNoneUnfinishedCandidate(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	f.exec(`INSERT INTO sleep_rollout_packets(source_id,candidate_id,revision,wake_date,raw_payload,candidate,legacy_payload)
		VALUES('watch','c1',1,$1::text::date,'\x00','{"id":"c1"}','null')`, f.day(0))
	got := f.eligibility()
	f.expect(got, SleepRolloutPathNone, "unfinished candidate")
	if got.TenantBacklog.PendingCandidatePackets.Count != 1 || got.Dates.Pending.Count == 0 {
		t.Fatalf("backlog: %+v pending=%+v", got.TenantBacklog, got.Dates.Pending)
	}
}

func TestSleepEligibilityLegacyNoneRevisionBoundSelections(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	f.exec(`UPDATE sleep_rollout_daily SET episode_selection='{"policy":"x"}' WHERE wake_date=$1::text::date`, f.day(0))
	f.expect(f.eligibility(), SleepRolloutPathNone, "revision-bound selection")
}

func TestSleepEligibilityLegacyNoneWithoutPreparationWindow(t *testing.T) {
	f := newEligibilityFixture(t)
	f.setting(SleepRolloutModeSetting, "prepare")
	f.expect(f.eligibility(), SleepRolloutPathNone, "preparation_window")
}

func TestSleepEligibilityReportsAlreadyServing(t *testing.T) {
	f := newEligibilityFixture(t)
	f.setting(SleepRolloutModeSetting, "serve")
	f.setting(sleepRolloutPublicationSetting, fmt.Sprintf(`{"active":true,"tenant":%q,"from":%q,"through":%q}`, f.tenant, f.day(-1), f.day(0)))
	got := f.eligibility()
	f.expect(got, SleepRolloutPathNone, "already serving")
	if !got.Publication.Active || got.Publication.RevisionBound {
		t.Fatalf("publication: %+v", got.Publication)
	}
}

func TestSleepEligibilitySessionIsReadOnly(t *testing.T) {
	f := newEligibilityFixture(t)
	f.projection(-1, 0, "watch")
	ctx := context.Background()
	var before int
	if err := f.admin.QueryRow(ctx, `SELECT count(*) FROM settings`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO settings(key,value) VALUES ('elig_probe','1')`,
		`CREATE TABLE elig_probe(id int)`,
		`UPDATE settings SET value='x'`,
		`DELETE FROM settings`,
	} {
		if _, err := f.report.pool.Exec(ctx, statement); err == nil {
			t.Fatalf("write succeeded through the report pool: %s", statement)
		} else if !strings.Contains(err.Error(), "read-only") {
			t.Fatalf("unexpected error for %s: %v", statement, err)
		}
	}
	var mode string
	if err := f.report.pool.QueryRow(ctx, `SHOW default_transaction_read_only`).Scan(&mode); err != nil || mode != "on" {
		t.Fatalf("session mode %q, %v", mode, err)
	}
	f.eligibility()
	var after int
	if err := f.admin.QueryRow(ctx, `SELECT count(*) FROM settings`).Scan(&after); err != nil || after != before {
		t.Fatalf("settings changed: %d -> %d (%v)", before, after, err)
	}
}

func TestSleepEligibilityRefusesInvalidSchemaName(t *testing.T) {
	dsn := testdb.DSN(t)
	for _, schema := range []string{"Health", "a,b", "x;drop", "a b", ""} {
		if schema == "" {
			continue
		}
		if _, err := OpenSleepRolloutReportDB(context.Background(), dsn, schema); err == nil {
			t.Fatalf("accepted schema %q", schema)
		}
	}
}

func (f *eligibilityFixture) eligibilityWith(opts SleepRolloutEligibilityOptions) SleepRolloutEligibility {
	f.t.Helper()
	if opts.ListLimit == 0 {
		opts.ListLimit = 10
	}
	got, err := f.report.SleepRolloutEligibility(context.Background(), opts)
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

func allFlags() *SleepRolloutFlags {
	return &SleepRolloutFlags{SleepV2: true, GoProjection: true, Serve: true}
}

func (f *eligibilityFixture) readyRevisionBound() {
	f.projection(-2, 0, "watch")
	for offset := -2; offset <= 0; offset++ {
		f.ownedDay(offset, true)
	}
}

func TestSleepEligibilitySwitchEligibilityUsesWriterPathSelection(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	// Without assumed flags the data decision stands but the switch is unverified.
	got := f.eligibility()
	if got.DataReadiness.Path != SleepRolloutPathRevisionBound || got.SwitchEligibility.Status != SleepSwitchUnverifiedFlags ||
		len(got.SwitchEligibility.RequiredFlags) != 3 {
		t.Fatalf("default: %+v %+v", got.DataReadiness, got.SwitchEligibility)
	}
	for _, tc := range []struct {
		name   string
		flags  SleepRolloutFlags
		status string
	}{
		{"all flags", SleepRolloutFlags{true, true, true}, SleepSwitchEligible},
		{"serve off", SleepRolloutFlags{true, true, false}, SleepSwitchBlocked},
		{"v2 off", SleepRolloutFlags{false, true, true}, SleepSwitchBlocked},
		{"projection flag off takes legacy path", SleepRolloutFlags{true, false, true}, SleepSwitchBlocked},
	} {
		flags := tc.flags
		got := f.eligibilityWith(SleepRolloutEligibilityOptions{Now: time.Time{}, AssumeFlags: &flags})
		if got.SwitchEligibility.Status != tc.status {
			t.Fatalf("%s: %+v", tc.name, got.SwitchEligibility)
		}
		// The report's path agrees with the writer function it reuses.
		want := flags.ActivationPath(true)
		if tc.status == SleepSwitchEligible && want != SleepRolloutPathRevisionBound {
			t.Fatalf("%s: writer path %q", tc.name, want)
		}
	}
}

func TestSleepEligibilitySimulationNeverDecidesSwitch(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{Now: f.now.AddDate(0, 0, -1), AssumeFlags: allFlags()})
	if !got.Simulation || got.SwitchEligibility.Status != SleepSwitchSimulation {
		t.Fatalf("%+v", got.SwitchEligibility)
	}
	if live := f.eligibility(); live.Simulation {
		t.Fatal("live report labelled simulation")
	}
}

func TestSleepEligibilityLegacySwitchEligibleWithAssumedFlags(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{AssumeFlags: &SleepRolloutFlags{SleepV2: true, Serve: true}})
	if got.SwitchEligibility.Status != SleepSwitchEligible || got.SwitchEligibility.Path != SleepRolloutPathLegacySwitch {
		t.Fatalf("%+v", got.SwitchEligibility)
	}
	if got.Audit.Evidence != "" {
		t.Fatal("evidence must be opt-in")
	}
	if !strings.Contains(strings.Join(got.SwitchEligibility.Reasons, " "), "--evidence") {
		t.Fatalf("expected an evidence hint: %+v", got.SwitchEligibility)
	}
}

func TestSleepEligibilityKnownBlockersShortCircuitTheAudit(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	f.exec(`INSERT INTO sleep_rollout_packets(source_id,candidate_id,revision,wake_date,raw_payload,candidate,legacy_payload)
		VALUES('watch','c1',1,$1::text::date,'\x00','{"id":"c1"}','null')`, f.day(0))
	got := f.eligibility()
	if got.Audit != nil || got.AuditSkipped == "" || got.DataReadiness.Path != SleepRolloutPathNone {
		t.Fatalf("expected a skipped audit: %+v", got)
	}
	full := f.eligibilityWith(SleepRolloutEligibilityOptions{FullAudit: true})
	if full.Audit == nil || full.Audit.Evidence != "" {
		t.Fatalf("full audit should run without evidence: %+v", full.Audit)
	}
}

func TestSleepEligibilityEvidenceMatchesTheSwitchAndRejectsChange(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{WithEvidence: true, AssumeFlags: &SleepRolloutFlags{SleepV2: true, Serve: true}})
	if got.SwitchEligibility.Status != SleepSwitchEligible || got.Audit.Evidence == "" {
		t.Fatalf("%+v", got)
	}
	restricted := &DB{pool: f.admin, sleepRolloutTenant: true}
	// Evidence changes after the report: the real switch rejects it.
	f.setting("elig_unrelated", "changed")
	if _, err := restricted.SwitchSleepRollout(context.Background(), f.tenant, got.Audit.From, got.Audit.Through, got.Audit.Evidence, true); !errors.Is(err, ErrSleepRolloutEvidenceChanged) {
		t.Fatalf("stale evidence must be rejected, got %v", err)
	}
	fresh := f.eligibilityWith(SleepRolloutEligibilityOptions{WithEvidence: true})
	if fresh.Audit.Evidence == got.Audit.Evidence {
		t.Fatal("evidence did not change")
	}
	publication, err := restricted.SwitchSleepRollout(context.Background(), f.tenant, fresh.Audit.From, fresh.Audit.Through, fresh.Audit.Evidence, true)
	if err != nil || !publication.Active || publication.Projection != nil {
		t.Fatalf("reported hash must be accepted by the switch: %+v %v", publication, err)
	}
}

func TestSleepEligibilityRevisionBoundParityWithTheSwitch(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{AssumeFlags: allFlags()})
	if got.SwitchEligibility.Status != SleepSwitchEligible || got.Audit.Evidence == "" {
		t.Fatalf("%+v", got)
	}
	restricted := &DB{pool: f.admin, sleepRolloutTenant: true}
	f.exec(`UPDATE sleep_rollout_results SET generation=generation+1 WHERE day=$1::text::date`, f.day(0))
	if _, err := restricted.SwitchSleepRollout(context.Background(), f.tenant, got.Audit.From, got.Audit.Through, got.Audit.Evidence, true); !errors.Is(err, ErrSleepRolloutEvidenceChanged) {
		t.Fatalf("stale evidence must be rejected, got %v", err)
	}
	fresh := f.eligibilityWith(SleepRolloutEligibilityOptions{AssumeFlags: allFlags()})
	publication, err := restricted.SwitchSleepRollout(context.Background(), f.tenant, fresh.Audit.From, fresh.Audit.Through, fresh.Audit.Evidence, true)
	if err != nil || !publication.Active || publication.Projection == nil {
		t.Fatalf("reported hash must be accepted by the switch: %+v %v", publication, err)
	}
}

func TestSleepEligibilityNoDataReadinessMeansTheSwitchRejects(t *testing.T) {
	f := newEligibilityFixture(t)
	f.projection(-2, 0, "watch") // nothing owned
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{AssumeFlags: allFlags()})
	if got.SwitchEligibility.Status != SleepSwitchBlocked {
		t.Fatalf("%+v", got.SwitchEligibility)
	}
	restricted := &DB{pool: f.admin, sleepRolloutTenant: true}
	if _, err := restricted.SwitchSleepRollout(context.Background(), f.tenant, got.Audit.From, got.Audit.Through, got.Audit.Evidence, true); err == nil {
		t.Fatal("the switch accepted data the report called not ready")
	}
}

func TestSleepEligibilityRegistryIdentityMismatchIsAnError(t *testing.T) {
	f := newEligibilityFixture(t)
	registry := &RegistryTenant{Profile: "p", Schema: f.schema, TenantID: uuid.New(), IsolationReady: true,
		ContractVersion: SchemaContractVersion, ContractChecksum: SchemaContractChecksum()}
	_, err := f.report.SleepRolloutEligibility(context.Background(), SleepRolloutEligibilityOptions{Registry: registry})
	if !errors.Is(err, ErrSleepRolloutTenantMismatch) {
		t.Fatalf("a valid marker of another tenant must be rejected: %v", err)
	}
	registry.TenantID = uuid.Nil
	if _, err := f.report.SleepRolloutEligibility(context.Background(), SleepRolloutEligibilityOptions{Registry: registry}); !errors.Is(err, ErrSleepRolloutTenantMismatch) {
		t.Fatalf("a registry row without a tenant id must be rejected: %v", err)
	}
	registry.TenantID = f.tenant
	f.setting(SleepRolloutModeSetting, "off")
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{Registry: registry})
	if len(got.DataReadiness.Reasons) == 0 || got.DataReadiness.Path != SleepRolloutPathNone {
		t.Fatalf("%+v", got.DataReadiness)
	}
	registry.IsolationReady = false
	got = f.eligibilityWith(SleepRolloutEligibilityOptions{Registry: registry})
	if !strings.Contains(strings.Join(got.DataReadiness.Reasons, " "), "db_isolation_ready") {
		t.Fatalf("unready isolation must be surfaced: %+v", got.DataReadiness)
	}
}

func TestSleepEligibilityPendingDatesAreDeduplicatedBeforeTruncation(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	dirty := map[string]uint64{}
	for i := 1; i <= 40; i++ {
		dirty[f.now.AddDate(0, 0, -i-10).Format(time.DateOnly)] = 1
	}
	// A packet date that is also dirty must be counted once.
	overlap := f.now.AddDate(0, 0, -11).Format(time.DateOnly)
	f.exec(`INSERT INTO sleep_rollout_packets(source_id,candidate_id,revision,wake_date,raw_payload,candidate,legacy_payload)
		VALUES('watch','c1',1,$1::text::date,'\x00','{"id":"c1"}','null')`, overlap)
	// An observation-only packet is a separate tenant-wide backlog but still blocks.
	f.exec(`INSERT INTO sleep_rollout_packets(source_id,candidate_id,revision,wake_date,raw_payload,candidate,legacy_payload)
		VALUES('watch','o1',1,$1::text::date,'\x00','{"observation":{}}','null')`, f.day(-1))
	state, err := encodeCacheMaintenanceState(CacheMaintenanceState{Version: cacheMaintenanceJournalVersion, Generation: 1, Dirty: dirty})
	if err != nil {
		t.Fatal(err)
	}
	f.setting(cacheMaintenanceSettingKey, state)
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{ListLimit: 31})
	if got.Dates.Pending.Count != 41 || !got.Dates.Pending.Truncated || len(got.Dates.Pending.Dates) != 31 {
		t.Fatalf("pending: %+v", got.Dates.Pending)
	}
	if got.TenantBacklog.PendingObservationPackets.Count != 1 || got.TenantBacklog.PendingCandidatePackets.Count != 1 {
		t.Fatalf("backlog: %+v", got.TenantBacklog)
	}
	if !strings.Contains(strings.Join(got.DataReadiness.Reasons, " "), "early observations") {
		t.Fatalf("an observation-only packet must block legacy: %v", got.DataReadiness.Reasons)
	}
}

func TestSleepEligibilityRevisionBoundPendingUsesWindowSemantics(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	inside := f.day(-1)
	f.exec(`INSERT INTO sleep_rollout_packets(source_id,candidate_id,revision,wake_date,raw_payload,candidate,legacy_payload)
		VALUES('watch','in',1,$1::text::date,'\x00','{}','null')`, inside)
	f.exec(`INSERT INTO sleep_rollout_packets(source_id,candidate_id,revision,wake_date,raw_payload,candidate,legacy_payload)
		VALUES('watch','far',1,'2020-01-01','\x00','{}','null')`)
	got := f.eligibility()
	if got.Dates.Pending.Count != 1 || got.Dates.Pending.Dates[0] != inside {
		t.Fatalf("only window-touching packets are path-pending: %+v", got.Dates.Pending)
	}
	if got.TenantBacklog.PendingCandidatePackets.Count != 2 {
		t.Fatalf("tenant backlog should list both: %+v", got.TenantBacklog)
	}
}

func TestSleepEligibilityEvidenceTimeoutMarksReportIncomplete(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	f.exec(`INSERT INTO health_records(payload) VALUES ('{}')`)
	f.exec(`INSERT INTO metric_points(health_record_id,metric_name,date,qty,source)
		SELECT (SELECT max(id) FROM health_records),'m',(date '2020-01-01'+(i%3000))::text||' '||lpad((i/3000)::text,6,'0'),1,'s'||i
		FROM generate_series(1,300000) i`)
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{WithEvidence: true, EvidenceTimeout: time.Millisecond,
		AssumeFlags: &SleepRolloutFlags{SleepV2: true, Serve: true}})
	if got.Incomplete == "" || got.Audit == nil || got.Audit.Evidence != "" || got.SwitchEligibility.Status != SleepSwitchIncomplete {
		t.Fatalf("timeout must leave an incomplete report: %+v %+v", got.Incomplete, got.SwitchEligibility)
	}
	if got.Audit.ExpectedDates != 3 {
		t.Fatalf("the audit survives the evidence timeout: %+v", got.Audit)
	}
}

const sentinel = "SECRETSENTINEL"

func TestSleepEligibilityOutputNeverEchoesStoredText(t *testing.T) {
	f := newEligibilityFixture(t)
	f.setting(SleepRolloutModeSetting, sentinel+"mode")
	f.setting(sleepRolloutPreparationWindowSetting, `{"from":"`+sentinel+`","through":"`+sentinel+`"}`)
	f.setting(SleepGoProjectionSetting, `{"from":"`+sentinel+`","through":"`+sentinel+`","sources":["`+sentinel+`"]}`)
	f.setting(cacheMaintenanceSettingKey, `{"version":1,"`+sentinel+`":1}`)
	f.setting(sleepRolloutPublicationSetting, `{"active":false,"from":"`+sentinel+`","through":"x"}`)
	check := func(label string, got SleepRolloutEligibility) {
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), sentinel) {
			t.Fatalf("%s leaked stored text: %s", label, raw)
		}
	}
	got := f.eligibility()
	if got.Mode != "unknown" {
		t.Fatalf("mode %q", got.Mode)
	}
	check("unknown mode", got)
	f.setting(SleepRolloutModeSetting, "prepare")
	got = f.eligibility()
	check("prepare, malformed window", got)
	f.setting(sleepRolloutPublicationSetting, `{"active":false}`)
	f.exec(`DELETE FROM settings WHERE key=$1`, SleepGoProjectionSetting)
	got, err := f.report.SleepRolloutEligibility(context.Background(), SleepRolloutEligibilityOptions{FullAudit: true})
	if err == nil {
		check("legacy with a malformed journal", got)
	} else if strings.Contains(SafeSleepRolloutReportError(err), sentinel) {
		t.Fatal("error text leaked stored content")
	}
	for _, err := range []error{errors.New(sentinel), fmt.Errorf("wrap: %w", errors.New(sentinel))} {
		if strings.Contains(SafeSleepRolloutReportError(err), sentinel) {
			t.Fatal("unknown errors must be reduced to a category")
		}
	}
}

func (f *eligibilityFixture) storedProjection(valid bool) {
	f.t.Helper()
	if valid {
		f.setting(SleepGoProjectionSetting, fmt.Sprintf(`{"from":%q,"through":%q,"sources":["watch"]}`, f.day(-2), f.day(0)))
	} else {
		f.setting(SleepGoProjectionSetting, `{"from":"x"}`)
	}
}

func TestSleepEligibilityLegacyPathWithStoredProjectionMatchesTheWriter(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	f.storedProjection(true)
	// The report process environment must not influence the evaluation.
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	// The default invocation cannot rule out the legacy path it has not evaluated.
	def := f.eligibilityWith(SleepRolloutEligibilityOptions{})
	if def.SwitchEligibility.Status != SleepSwitchUnverifiedFlags || len(def.SwitchEligibility.RequiredFlags) != 2 {
		t.Fatalf("default invocation must be unverified, not blocked: %+v", def.SwitchEligibility)
	}
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{WithEvidence: true, AssumeFlags: &SleepRolloutFlags{SleepV2: true, Serve: true}})
	if got.DataReadiness.Path != SleepRolloutPathLegacySwitch || got.SwitchEligibility.Status != SleepSwitchEligible || got.Audit.Kind != "legacy" {
		t.Fatalf("%+v %+v", got.DataReadiness, got.SwitchEligibility)
	}
	// The real switch, run with exactly the assumed flags, accepts this state.
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	restricted := &DB{pool: f.admin, sleepRolloutTenant: true}
	publication, err := restricted.SwitchSleepRollout(context.Background(), f.tenant, got.Audit.From, got.Audit.Through, got.Audit.Evidence, true)
	if err != nil || !publication.Active || publication.Projection != nil {
		t.Fatalf("the writer must accept the reported legacy state: %+v %v", publication, err)
	}
}

func TestSleepEligibilityProjectionFlagSelectsTheRevisionBoundAudit(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2) // legacy-ready, but the stored projection owns nothing
	f.storedProjection(true)
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{AssumeFlags: allFlags()})
	if got.SwitchEligibility.Status != SleepSwitchBlocked || got.DataReadiness.Path != SleepRolloutPathNone || got.Audit == nil || got.Audit.Kind != "revision-bound" {
		t.Fatalf("with the projection flag the writer takes the revision-bound path: %+v %+v", got.DataReadiness, got.SwitchEligibility)
	}
}

func TestSleepEligibilityInvalidProjectionIsIgnoredOnlyWhenTheFlagIsOff(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	f.storedProjection(false)
	off := f.eligibilityWith(SleepRolloutEligibilityOptions{AssumeFlags: &SleepRolloutFlags{SleepV2: true, Serve: true}})
	if off.SwitchEligibility.Status != SleepSwitchEligible {
		t.Fatalf("flag off: %+v %+v", off.DataReadiness, off.SwitchEligibility)
	}
	on := f.eligibilityWith(SleepRolloutEligibilityOptions{AssumeFlags: allFlags()})
	if on.SwitchEligibility.Status != SleepSwitchBlocked || len(on.DataReadiness.Reasons) == 0 {
		t.Fatalf("flag on: %+v %+v", on.DataReadiness, on.SwitchEligibility)
	}
}

func TestSleepEligibilityRegistryRequiresAnEstablishedIdentity(t *testing.T) {
	f := newEligibilityFixture(t)
	f.setting(SleepRolloutModeSetting, "off")
	f.exec(`DELETE FROM __tenant_identity`)
	registry := &RegistryTenant{Profile: "p", Schema: f.schema, TenantID: f.tenant, IsolationReady: true,
		ContractVersion: SchemaContractVersion, ContractChecksum: SchemaContractChecksum()}
	_, err := f.report.SleepRolloutEligibility(context.Background(), SleepRolloutEligibilityOptions{Registry: registry})
	if !errors.Is(err, ErrSleepRolloutIdentityUnverified) {
		t.Fatalf("an empty marker must be an error in registry mode: %v", err)
	}
	// Without a registry binding the report still explains the blocker.
	got := f.eligibility()
	if got.DataReadiness.Path != SleepRolloutPathNone {
		t.Fatalf("%+v", got.DataReadiness)
	}
}

func TestSleepEligibilityExplicitZeroClockIsASimulation(t *testing.T) {
	f := newEligibilityFixture(t)
	f.readyRevisionBound()
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{Simulate: true, AssumeFlags: allFlags()})
	if !got.Simulation || got.SwitchEligibility.Status != SleepSwitchSimulation || got.Today != "0001-01-01" {
		t.Fatalf("%+v today=%s", got.SwitchEligibility, got.Today)
	}
}

func TestSleepEligibilityTenantTimezoneAcrossTheDateBoundary(t *testing.T) {
	f := newEligibilityFixture(t)
	f.setting("timezone", "Pacific/Auckland")
	utc := time.Date(2026, 12, 4, 20, 0, 0, 0, time.UTC) // already 2026-12-05 in Auckland
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{Simulate: true, Now: utc})
	if got.Today != "2026-12-05" || got.Timezone != "Pacific/Auckland" {
		t.Fatalf("today=%s tz=%s", got.Today, got.Timezone)
	}
	// The report's resolver agrees with the writer-side resolver.
	tx, err := f.admin.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	loc, err := reportLocation(context.Background(), tx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: context.Background()}}
	if err != nil || loc.String() != unit.reportTZLocation().String() {
		t.Fatalf("resolver mismatch: %v %v", loc, err)
	}
}

func TestSleepEligibilityEvidenceDeadlineKeepsTheAudit(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	original := computeSleepRolloutEvidence
	defer func() { computeSleepRolloutEvidence = original }()
	// Cumulative time across statements exhausts the Go deadline; no SQLSTATE.
	computeSleepRolloutEvidence = func(context.Context, pgx.Tx, uuid.UUID, string, string) (string, error) {
		return "", fmt.Errorf("timeout: %w", context.DeadlineExceeded)
	}
	got := f.eligibilityWith(SleepRolloutEligibilityOptions{WithEvidence: true, AssumeFlags: &SleepRolloutFlags{SleepV2: true, Serve: true}})
	if got.Incomplete == "" || got.Audit == nil || got.Audit.ExpectedDates != 3 || got.SwitchEligibility.Status != SleepSwitchIncomplete {
		t.Fatalf("the audit must survive: %+v", got)
	}
	// Any other failure is still an error.
	computeSleepRolloutEvidence = func(context.Context, pgx.Tx, uuid.UUID, string, string) (string, error) {
		return "", errors.New("boom")
	}
	if _, err := f.report.SleepRolloutEligibility(context.Background(), SleepRolloutEligibilityOptions{WithEvidence: true}); err == nil {
		t.Fatal("a non-timeout failure must not be swallowed")
	}
}

func TestSleepEligibilityServeModeWithoutPublicationIsInconsistent(t *testing.T) {
	f := newEligibilityFixture(t)
	f.setting(SleepRolloutModeSetting, "serve")
	got := f.eligibility()
	f.expect(got, SleepRolloutPathNone, "inconsistent state")
	if got.Publication.Present {
		t.Fatalf("%+v", got.Publication)
	}
}

func TestSleepEligibilityOversizedPublicationProjectionIsRejectedBeforeTheAudit(t *testing.T) {
	f := newEligibilityFixture(t)
	f.setting(SleepRolloutModeSetting, "prepare")
	f.setting(sleepRolloutPublicationSetting, fmt.Sprintf(
		`{"active":false,"tenant":%q,"from":%q,"through":%q,"projection":{"from":%q,"through":%q,"sources":["watch"]}}`,
		f.tenant, f.day(-30), f.day(0), f.day(-30), f.day(0)))
	got := f.eligibility()
	if got.Audit != nil || got.Projection.Valid || got.DataReadiness.Path != SleepRolloutPathNone ||
		!strings.Contains(strings.Join(got.DataReadiness.Reasons, " "), "validation") {
		t.Fatalf("an oversized publication projection must not reach the audit: %+v %+v", got.Projection, got.DataReadiness)
	}
	// A reversed window and an empty source set are rejected the same way.
	for _, projection := range []string{
		fmt.Sprintf(`{"from":%q,"through":%q,"sources":["watch"]}`, f.day(0), f.day(-1)),
		fmt.Sprintf(`{"from":%q,"through":%q,"sources":[]}`, f.day(-1), f.day(0)),
	} {
		f.setting(sleepRolloutPublicationSetting, fmt.Sprintf(`{"active":false,"tenant":%q,"from":%q,"through":%q,"projection":%s}`,
			f.tenant, f.day(-1), f.day(0), projection))
		if r := f.eligibility(); r.Audit != nil || r.Projection.Valid {
			t.Fatalf("invalid publication projection accepted: %s", projection)
		}
	}
	// A valid one still reaches the audit.
	f.setting(sleepRolloutPublicationSetting, fmt.Sprintf(`{"active":false,"tenant":%q,"from":%q,"through":%q,"projection":{"from":%q,"through":%q,"sources":["watch"]}}`,
		f.tenant, f.day(-1), f.day(0), f.day(-1), f.day(0)))
	if r := f.eligibility(); r.Audit == nil || !r.Projection.Valid {
		t.Fatalf("valid publication projection must be audited: %+v", r.Projection)
	}
}

// Default invocation, malformed prepare projection setting, legacy-ready data:
// the writer accepts legacy under V2,SERVE, so the verdict is not "blocked".
func TestSleepEligibilityDefaultVerdictIgnoresAMalformedProjectionSetting(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2)
	f.storedProjection(false)
	def := f.eligibilityWith(SleepRolloutEligibilityOptions{WithEvidence: true})
	if def.SwitchEligibility.Status != SleepSwitchUnverifiedFlags || def.LegacyAlternative == nil || len(def.LegacyAlternative.Reasons) != 0 {
		t.Fatalf("default: %+v alt=%+v", def.SwitchEligibility, def.LegacyAlternative)
	}
	assumed := f.eligibilityWith(SleepRolloutEligibilityOptions{WithEvidence: true, AssumeFlags: &SleepRolloutFlags{SleepV2: true, Serve: true}})
	if assumed.SwitchEligibility.Status != SleepSwitchEligible {
		t.Fatalf("assumed: %+v", assumed.SwitchEligibility)
	}
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "")
	restricted := &DB{pool: f.admin, sleepRolloutTenant: true}
	if pub, err := restricted.SwitchSleepRollout(context.Background(), f.tenant, assumed.Audit.From, assumed.Audit.Through, assumed.Audit.Evidence, true); err != nil || !pub.Active {
		t.Fatalf("the writer must accept what the default verdict left open: %+v %v", pub, err)
	}
}

// Default invocation, inactive publication owning a valid projection with no
// verified dates: the publication rules the legacy path out for every flag set.
func TestSleepEligibilityDefaultVerdictBlockedByAPublicationProjection(t *testing.T) {
	f := newEligibilityFixture(t)
	f.legacy(-2, -2) // otherwise legacy-ready data
	f.setting(sleepRolloutPublicationSetting, fmt.Sprintf(`{"active":false,"tenant":%q,"from":%q,"through":%q,"projection":{"from":%q,"through":%q,"sources":["watch"]}}`,
		f.tenant, f.day(-2), f.day(0), f.day(-2), f.day(0)))
	def := f.eligibility()
	if def.SwitchEligibility.Status != SleepSwitchBlocked || def.LegacyAlternative == nil || len(def.LegacyAlternative.Reasons) == 0 {
		t.Fatalf("default: %+v alt=%+v", def.SwitchEligibility, def.LegacyAlternative)
	}
	if strings.Contains(strings.Join(def.DataReadiness.Notes, " "), "--assume-flags") {
		t.Fatalf("legacy was already evaluated; no rerun advice expected: %v", def.DataReadiness.Notes)
	}
	for _, flags := range []SleepRolloutFlags{{SleepV2: true, Serve: true}, {SleepV2: true, GoProjection: true, Serve: true}} {
		flags := flags
		if got := f.eligibilityWith(SleepRolloutEligibilityOptions{AssumeFlags: &flags}); got.SwitchEligibility.Status != SleepSwitchBlocked {
			t.Fatalf("flags %+v: %+v", flags, got.SwitchEligibility)
		}
	}
	// The real writer agrees under V2,SERVE with the projection flag cleared:
	// with the current legacy fingerprint it gets past the evidence check and
	// is rejected by the preparation gate, not by stale evidence.
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "")
	tx, err := f.admin.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := sleepRolloutEvidence(context.Background(), tx, f.tenant, f.day(-2), f.day(0))
	_ = tx.Rollback(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	restricted := &DB{pool: f.admin, sleepRolloutTenant: true}
	_, err = restricted.SwitchSleepRollout(context.Background(), f.tenant, f.day(-2), f.day(0), evidence, true)
	if err == nil || errors.Is(err, ErrSleepRolloutEvidenceChanged) || !strings.Contains(err.Error(), "preparation is incomplete") {
		t.Fatalf("expected the preparation-gate rejection, got %v", err)
	}
}
