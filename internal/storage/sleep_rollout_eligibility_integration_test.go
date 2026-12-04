package storage

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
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
	got, err := f.report.SleepRolloutEligibility(context.Background(), SleepRolloutEligibilityOptions{Now: f.now, ListLimit: 10})
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

func (f *eligibilityFixture) expect(got SleepRolloutEligibility, path, reasonPart string) {
	f.t.Helper()
	if got.Decision.Path != path {
		f.t.Fatalf("path=%s reasons=%v notes=%v want %s", got.Decision.Path, got.Decision.Reasons, got.Decision.Notes, path)
	}
	if reasonPart != "" && !slices.ContainsFunc(got.Decision.Reasons, func(r string) bool { return strings.Contains(r, reasonPart) }) {
		f.t.Fatalf("reasons %v lack %q", got.Decision.Reasons, reasonPart)
	}
	if path != SleepRolloutPathNone && len(got.Decision.Reasons) != 0 {
		f.t.Fatalf("eligible path has reasons: %v", got.Decision.Reasons)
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
	if got.Audit.Kind != "legacy" || got.Audit.MatchedDates != 3 || got.Dates.Verified.Count != 3 || got.Audit.Evidence == "" {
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
	if got.Unfinished.PendingPackets != 1 || got.Dates.Pending.Count == 0 {
		t.Fatalf("unfinished: %+v pending=%+v", got.Unfinished, got.Dates.Pending)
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
