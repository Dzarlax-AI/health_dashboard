package notify

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func TestDaytimeWindowAndDefaultOff(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		utc  string
		want bool
	}{{"2026-03-29T06:59:00Z", false}, {"2026-03-29T07:00:00Z", true}, {"2026-03-29T19:00:00Z", false}, {"2026-10-25T08:00:00Z", true}, {"2026-10-25T20:00:00Z", false}} {
		at, e := time.Parse(time.RFC3339, tt.utc)
		if e != nil {
			t.Fatal(e)
		}
		if got := daytimeWindow(at, loc, 9, 21); got != tt.want {
			t.Errorf("%s got %v", tt.utc, got)
		}
	}
	for _, tt := range []struct {
		hour int
		want bool
	}{{21, false}, {22, true}, {0, true}, {6, true}, {7, false}} {
		if got := daytimeWindow(time.Date(2026, 11, 9, tt.hour, 0, 0, 0, time.UTC), time.UTC, 22, 7); got != tt.want {
			t.Errorf("overnight hour %d got %v", tt.hour, got)
		}
	}
	// A disabled tenant must return before touching a DB or provider.
	MaybeFireDaytime(context.Background(), nil, Config{}, "", time.Now())
}

func TestDaytimeMessageUsesFinalizationTime(t *testing.T) {
	finalized := time.Date(2026, 11, 9, 10, 15, 0, 0, time.UTC)
	c := &daytimeCandidate{event: storage.ProactiveEventCandidate{PreviousConclusion: "moderate", CurrentConclusion: "push_hard"}, decision: &health.DailyDecision{Label: "Push hard"}, sleep: health.CompletedNightSleep{FinalizedAt: &finalized}}
	msg := formatDaytimeGuidance(c, Config{Timezone: "UTC", Lang: "en"}, "", finalized.Add(2*time.Hour))
	if !strings.Contains(msg, "2026-11-09 10:15") || strings.Contains(msg, "12:15") {
		t.Fatalf("wrong factual time: %q", msg)
	}
}

func TestDaytimeGuidanceRequiresSleepCause(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := testdb.NewPool(ctx, testdb.DSN(t), "")
	if err != nil {
		t.Fatal(err)
	}
	db := storage.NewFromPool(pool)
	defer db.Close()
	changed := func(a archivedGuidanceContext, b *health.BriefingResponse) bool {
		t.Helper()
		got, err := sleepChangedGuidance(ctx, db, a, b, "en")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	archived := archivedGuidanceContext{Decision: &health.DailyDecision{Mode: "moderate"}, Basis: map[string]string{"rule_version": "dashboard-guidance-caps-v1", "energy_action": "push_hard", "readiness_status": health.ReadinessServingFresh, "readiness_confidence": health.ReadinessConfidenceFinal, "sleep_confidence": health.SleepQualityConfidenceLow}}
	current := &health.BriefingResponse{DailyDecision: &health.DailyDecision{Mode: "push_hard"}, SleepQuality: &health.SleepQualityBreakdown{Confidence: health.SleepQualityConfidenceFinal}}
	if !changed(archived, current) {
		t.Fatal("final sleep should release the archived cap")
	}
	current.DailyDecision.Mode = "active_recovery"
	if changed(archived, current) {
		t.Fatal("energy-only movement must not trigger")
	}
	current.DailyDecision.Mode = "push_hard"
	archived.Basis["energy_action"] = "moderate"
	if changed(archived, current) {
		t.Fatal("missing causal counterfactual must not trigger")
	}
	archived.Basis["rule_version"] = "other"
	if changed(archived, current) {
		t.Fatal("unknown rule version must not trigger")
	}
}

type daytimeScenario struct {
	ctx  context.Context
	pool *pgxpool.Pool
	db   *storage.DB
	now  time.Time
	cfg  Config
	load func() (*health.BriefingResponse, error)
}

// newDaytimeScenario seeds a delivered morning report and a newer final night
// whose guidance mode differs, so the guidance-change rule is due.
func newDaytimeScenario(t *testing.T) daytimeScenario {
	t.Helper()
	dsn := testdb.DSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	schema := testdb.SchemaName("daytime_eval")
	bootstrap, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bootstrap.Close)
	if err = testdb.CreateSchema(ctx, bootstrap, schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testdb.DropSchema(context.Background(), bootstrap, schema) })
	pool, err := testdb.NewPool(ctx, dsn, schema)
	if err != nil {
		t.Fatal(err)
	}
	db := storage.NewFromPool(pool)
	t.Cleanup(db.Close)
	if err = db.EnsureAllTables(); err != nil {
		t.Fatal(err)
	}
	if err = db.EnsureReportHistoryTablesContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err = db.MigrateSchemaContractContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err = db.EnsureProactiveEventsTableContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err = db.EnsureCompletedNightSleepTableContext(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	date := now.Format("2006-01-02")
	key := "report:morning:" + date
	contextJSON := []byte(`{"decision":{"id":"old","mode":"moderate"},"sleep":{"input_hash":"old-night"},"guidance_basis":{"rule_version":"dashboard-guidance-caps-v1","energy_action":"push_hard","readiness_status":"fresh","readiness_confidence":"final","sleep_confidence":"low"}}`)
	morning := &storage.ReportHistory{DeliveryKey: &key, Kind: "morning", LocalDate: date, Timezone: "UTC", Language: "en", PlainBody: "morning", DecisionID: "old", Context: contextJSON}
	token, ok, err := db.ReserveArchivedReport(ctx, morning)
	if err != nil || !ok {
		t.Fatalf("morning: %v %v", ok, err)
	}
	if _, err = pool.Exec(ctx, `UPDATE report_history SET prepared_at=$2 WHERE id=$1`, morning.ID, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	aid, err := db.ReserveReportAttempt(ctx, morning.ID, "html", "morning", token)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.CompleteReportAttempt(ctx, aid, "sent", "", nil); err != nil {
		t.Fatal(err)
	}
	if err = db.CompleteNotificationDelivery(ctx, key, token, "sent", ""); err != nil {
		t.Fatal(err)
	}
	finalized := now.Add(-30 * time.Minute)
	night := health.CompletedNightSleep{WakeDate: date, DurationHours: 7.5, Source: "synthetic", SourceEpoch: "synthetic", InputHash: "new-night", AlgorithmVersion: "v1", CaptureCompleteness: health.NightCaptureComplete, DurationAssessment: health.NightDurationPlausible, FinalizationState: health.NightFinalFinal, ClaimEligibility: health.NightClaimEligible, ObservedAt: finalized, FinalizedAt: &finalized}
	if err = db.SaveCompletedNightSleep(ctx, night, nil); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Timezone: "UTC", Lang: "en", DaytimeEnabled: true, DaytimeStartHour: 9, DaytimeEndHour: 21}
	briefing := &health.BriefingResponse{Date: date, DailyDecision: &health.DailyDecision{ID: "new", Mode: "push_hard", Label: "Push hard"}, SleepQuality: &health.SleepQualityBreakdown{Confidence: health.SleepQualityConfidenceFinal}}
	load := func() (*health.BriefingResponse, error) { return briefing, nil }
	return daytimeScenario{ctx: ctx, pool: pool, db: db, now: now, cfg: cfg, load: load}
}

func TestDaytimeEvaluatorSendsFreshFinalSleepOnce(t *testing.T) {
	sc := newDaytimeScenario(t)
	ctx, db, pool, cfg, now, load := sc.ctx, sc.db, sc.pool, sc.cfg, sc.now, sc.load
	maybeFireDaytime(ctx, db, cfg, "", now, load)
	maybeFireDaytime(ctx, db, cfg, "", now.Add(time.Minute), load)
	maybeFireDaytime(ctx, db, cfg, "", now.Add(24*time.Hour), load)
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM inbox_items WHERE kind = 'guidance_change'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("guidance_change cards=%d err=%v, expected one", n, err)
	}
}

func TestConclusionChangeIsToldOnlyWhenCorrected(t *testing.T) {
	sc := newDaytimeScenario(t)
	date := sc.now.Format("2006-01-02")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := sc.pool.Exec(sc.ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(revision int, kind, change string, at time.Time) {
		exec(`insert into grid_day_conclusions (date, revision, local_hour, kind, part, reasons, night_partial, past_hour, change, memory, rule_version, published_at)
			values ($1,$2,10,$3,'day','{}',false,9,$4,'{}',1,$5)`, date, revision, kind, change, at)
	}
	exec(`update report_history set context = context || '{"conclusion":"usual"}'`)
	kind := "usual"
	load := func() (*health.BriefingResponse, error) {
		return &health.BriefingResponse{Date: date, DailyDecision: &health.DailyDecision{ID: "new", Mode: "push_hard"},
			Verdict: &health.InsightVerdict{State: "ready", Conclusion: kind, Title: "🍃 Take it easy", Reason: "A short night. Rest more.", UpdateLabel: "Updated at 11:30"}}, nil
	}
	cards := func(want int, why string) {
		t.Helper()
		maybeFireDaytime(sc.ctx, sc.db, sc.cfg, "", sc.now, load)
		var n int
		if err := sc.pool.QueryRow(sc.ctx, `SELECT count(*) FROM inbox_items WHERE kind = 'guidance_change'`).Scan(&n); err != nil || n != want {
			t.Fatalf("%s: cards=%d want %d (%v)", why, n, want, err)
		}
	}
	publish(1, "usual", "first", sc.now.Add(-2*time.Hour))
	cards(0, "the same conclusion")
	publish(2, "enough", "moved", sc.now.Add(-40*time.Minute))
	kind = "enough"
	cards(0, "the day went on")
	// Published while the report was being prepared, so earlier than the report.
	publish(3, "easy", "refined", sc.now.Add(-12*time.Hour))
	cards(0, "the briefing has not caught up")
	kind = "easy"
	cards(1, "a corrected conclusion")
	cards(1, "told once")
	var body string
	if err := sc.pool.QueryRow(sc.ctx, `select plain_body from report_history where kind='proactive'`).Scan(&body); err != nil || !strings.Contains(body, "Rest more.") || !strings.Contains(body, "Updated at 11:30") {
		t.Fatalf("body %q %v", body, err)
	}
}
