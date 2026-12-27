package notify

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

func TestDaytimeSleepAnalysisUpdateBeforeFinalityKeepsBothVersions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := testdb.NewPool(ctx, testdb.DSN(t), "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := testdb.SchemaName("sleep_analysis_revision")
	if err = testdb.CreateSchema(ctx, admin, schema); err != nil {
		t.Fatal(err)
	}
	defer testdb.DropSchema(context.Background(), admin, schema)
	pool, err := testdb.NewPool(ctx, testdb.DSN(t), schema)
	if err != nil {
		t.Fatal(err)
	}
	db := storage.NewFromPool(pool)
	defer db.Close()
	for _, ensure := range []func() error{db.EnsureAllTables, func() error { return db.EnsureReportHistoryTablesContext(ctx) }, func() error { return db.MigrateSchemaContractContext(ctx) }, func() error { return db.EnsureProactiveEventsTableContext(ctx) }, func() error { return db.EnsureCompletedNightSleepTableContext(ctx) }} {
		if err = ensure(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = pool.Exec(ctx, `ALTER TABLE metric_points ADD COLUMN IF NOT EXISTS quality TEXT NOT NULL DEFAULT 'ok', ADD COLUMN IF NOT EXISTS received_at TIMESTAMPTZ NOT NULL DEFAULT now()`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	date := now.Format("2006-01-02")
	hours := 6.0
	oldSleep := health.MorningReportSleep{ReportDate: date, Date: date, Hours: &hours, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional}
	initial := newSleepAnalysisSnapshot(oldSleep, "Initial analysis of six hours.")
	data, _ := json.Marshal(map[string]any{"sleep": oldSleep, "sleep_analysis": initial, "decision": &health.DailyDecision{ID: "same", Mode: "moderate"}})
	key := "report:morning:" + date
	morning := &storage.ReportHistory{DeliveryKey: &key, Kind: "morning", LocalDate: date, Timezone: "UTC", Language: "en", PlainBody: initial.Text, Context: data, DecisionID: "same"}
	token, reserved, err := db.ReserveArchivedReport(ctx, morning)
	if err != nil || !reserved {
		t.Fatalf("morning reservation: %v %v", reserved, err)
	}
	if _, err = pool.Exec(ctx, `UPDATE report_history SET prepared_at=$2 WHERE id=$1`, morning.ID, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	attempt, err := db.ReserveReportAttempt(ctx, morning.ID, "html", morning.PlainBody, token)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.CompleteReportAttempt(ctx, attempt, "sent", "", nil); err != nil {
		t.Fatal(err)
	}
	if err = db.CompleteNotificationDelivery(ctx, key, token, "sent", ""); err != nil {
		t.Fatal(err)
	}
	inboxCount := func() int {
		t.Helper()
		var n int
		if e := pool.QueryRow(ctx, `SELECT count(*) FROM inbox_items WHERE kind = 'sleep_update'`).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	cfg := Config{Lang: "en", Timezone: "UTC", DaytimeEnabled: true, DaytimeStartHour: 9, DaytimeEndHour: 21}
	b := &health.BriefingResponse{Date: date, DailyDecision: &health.DailyDecision{ID: "same", Mode: "moderate"}, Sleep: &health.SleepAnalysis{LatestDate: date, Nights: 7, TotalAvg: 7}}
	setNight := func(h float64, hash string, final bool) {
		t.Helper()
		b.Sleep.LatestTotal = &h
		b.Sleep.Sources = []health.SleepSourceSummary{{Source: "fixture", Total: h, Core: h - 2, Deep: 1, REM: 1, Awake: 0.1}}
		n := health.CompletedNightSleep{WakeDate: date, DurationHours: h, Source: "fixture", SourceEpoch: "fixture", InputHash: hash, AlgorithmVersion: "v1", CaptureCompleteness: health.NightCaptureComplete, DurationAssessment: health.NightDurationPlausible, FinalizationState: health.NightFinalProvisional, ClaimEligibility: health.NightClaimIneligible, ObservedAt: now}
		if final {
			n.FinalizationState = health.NightFinalFinal
			n.ClaimEligibility = health.NightClaimEligible
			n.FinalizedAt = &now
		}
		if e := db.SaveCompletedNightSleep(ctx, n, nil); e != nil {
			t.Fatal(e)
		}
	}
	load := func() (*health.BriefingResponse, error) { return b, nil }
	setNight(7.5, "late-data", false)
	aligned := b.Sleep.LatestTotal
	stale := 6.25
	b.Sleep.LatestTotal = &stale
	maybeFireDaytime(ctx, db, cfg, "", now, load)
	if inboxCount() != 0 {
		t.Fatal("an analysis update escaped while the aggregate cache lagged the canonical night")
	}
	b.Sleep.LatestTotal = aligned
	if candidate, e := evaluateSleepAnalysisUpdate(ctx, db, cfg, now, load); e != nil || candidate == nil {
		t.Fatalf("candidate missing: %v %+v", e, candidate)
	}
	maybeFireDaytime(ctx, db, cfg, "", now, load)
	maybeFireDaytime(ctx, db, cfg, "", now.Add(time.Minute), load)
	if n := inboxCount(); n != 1 {
		t.Fatalf("provisional analysis with unchanged day decision should publish once: %d", n)
	}
	delivered, err := db.LastDeliveredProactiveAnalysis(ctx, date, daytimeSleepAnalysisRule)
	if err != nil || delivered == nil {
		t.Fatalf("new analysis not archived: %v", err)
	}
	detail, err := db.GetReportHistory(ctx, delivered.ReportID)
	if err != nil || !strings.Contains(detail.PlainBody, "6 h → 7 h 30 min") {
		t.Fatalf("change not explained: %+v %v", detail, err)
	}
	original, err := db.GetReportHistory(ctx, morning.ID)
	if err != nil || original.PlainBody != initial.Text {
		t.Fatal("original analysis overwritten")
	}
	var saved map[string]any
	if json.Unmarshal(delivered.Context, &saved) != nil || saved["supersedes_report_id"] != morning.ID.String() {
		t.Fatalf("revision does not link to original: %s", delivered.Context)
	}
	setNight(7.5, "identical-new-sync", true)
	maybeFireDaytime(ctx, db, cfg, "", now.Add(61*time.Minute), load)
	if inboxCount() != 1 {
		t.Fatal("finality or sync hash alone sent a correction")
	}
}

func TestPreliminaryFirstNightAfterNightlessMorningReport(t *testing.T) {
	hours := 5.61
	old := 8.07
	night := health.MorningReportSleep{ReportDate: "2026-12-07", Date: "2026-12-07", Hours: &hours, Capture: health.NightCapturePartial, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional}
	nightless := health.MorningReportSleep{ReportDate: "2026-12-07", Date: "2026-12-06", Hours: &old, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible}

	got := preliminaryFirstNight(nightless, night, "2026-12-07", "en")
	if got == nil || got.Identity == "" || got.Text == "" {
		t.Fatalf("partial night after a night-less report must produce an update: %+v", got)
	}
	// The same facts, once complete, keep the identity: no repeat at noon.
	complete := night
	complete.Capture = health.NightCaptureComplete
	if health.SleepAnalysisIdentity(complete) != got.Identity {
		t.Fatal("complete night with unchanged facts must keep the preliminary identity")
	}
	// The previous report already described this date: normal path only.
	if preliminaryFirstNight(night, night, "2026-12-07", "en") != nil {
		t.Fatal("report that already had the night must not get a preliminary update")
	}
	// Implausible or missing night stays silent.
	short := night
	short.Assessment = health.NightDurationUnknown
	if preliminaryFirstNight(nightless, short, "2026-12-07", "en") != nil {
		t.Fatal("unassessed night must not trigger")
	}
	if preliminaryFirstNight(nightless, nightless, "2026-12-07", "en") != nil {
		t.Fatal("older night must not trigger")
	}
}

func TestSleepAnalysisUpdateFormatFirstNightHasNoBefore(t *testing.T) {
	cur, prev := 5.61, 8.07
	c := &sleepAnalysisUpdate{
		previous: sleepAnalysisSnapshot{Sleep: health.MorningReportSleep{Date: "2026-12-06", Hours: &prev}},
		current:  sleepAnalysisSnapshot{Text: "text", Sleep: health.MorningReportSleep{Date: "2026-12-07", Hours: &cur}},
	}
	msg := formatSleepAnalysisUpdate(c, "en")
	if strings.Contains(msg, "→") || !strings.Contains(msg, formatSleepDuration(cur, "en")) {
		t.Fatalf("unexpected message: %q", msg)
	}
}

func TestPreliminaryFirstNightSameDayRowWithoutHours(t *testing.T) {
	hours := 5.61
	night := health.MorningReportSleep{ReportDate: "2026-12-07", Date: "2026-12-07", Hours: &hours, Capture: health.NightCapturePartial, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional}
	zero := 0.0
	for name, previous := range map[string]health.MorningReportSleep{
		"nil hours":  {ReportDate: "2026-12-07", Date: "2026-12-07", Capture: health.NightCaptureUnknown},
		"zero hours": {ReportDate: "2026-12-07", Date: "2026-12-07", Hours: &zero},
	} {
		if preliminaryFirstNight(previous, night, "2026-12-07", "en") == nil {
			t.Errorf("%s: night-less same-day row must not suppress the first partial night", name)
		}
	}
}

func TestPreliminarySleepUpdateIsNotRepeatedAtCompletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	admin, err := testdb.NewPool(ctx, testdb.DSN(t), "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := testdb.SchemaName("sleep_analysis_prelim")
	if err = testdb.CreateSchema(ctx, admin, schema); err != nil {
		t.Fatal(err)
	}
	defer testdb.DropSchema(context.Background(), admin, schema)
	pool, err := testdb.NewPool(ctx, testdb.DSN(t), schema)
	if err != nil {
		t.Fatal(err)
	}
	db := storage.NewFromPool(pool)
	defer db.Close()
	for _, ensure := range []func() error{db.EnsureAllTables, func() error { return db.EnsureReportHistoryTablesContext(ctx) }, func() error { return db.MigrateSchemaContractContext(ctx) }, func() error { return db.EnsureProactiveEventsTableContext(ctx) }, func() error { return db.EnsureCompletedNightSleepTableContext(ctx) }} {
		if err = ensure(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = pool.Exec(ctx, `ALTER TABLE metric_points ADD COLUMN IF NOT EXISTS quality TEXT NOT NULL DEFAULT 'ok', ADD COLUMN IF NOT EXISTS received_at TIMESTAMPTZ NOT NULL DEFAULT now()`); err != nil {
		t.Fatal(err)
	}
	morningAt := time.Date(2026, 12, 7, 10, 30, 0, 0, time.UTC)
	date := morningAt.Format("2006-01-02")
	save := func(wake string, h float64, capture string, final bool, hash string) {
		t.Helper()
		n := health.CompletedNightSleep{WakeDate: wake, DurationHours: h, Source: "fixture", SourceEpoch: "fixture", InputHash: hash, AlgorithmVersion: "v1", CaptureCompleteness: capture, DurationAssessment: health.NightDurationPlausible, FinalizationState: health.NightFinalProvisional, ClaimEligibility: health.NightClaimIneligible, ObservedAt: morningAt}
		if final {
			n.FinalizationState, n.ClaimEligibility, n.FinalizedAt = health.NightFinalFinal, health.NightClaimEligible, &morningAt
		}
		if e := db.SaveCompletedNightSleep(ctx, n, nil); e != nil {
			t.Fatal(e)
		}
		// The row of the day (grid_sleep_days) says that the night is over.
		if _, e := pool.Exec(ctx, `insert into grid_sleep_days (date,source,method,night_hours,nap_hours,total_hours,provisional,over_at,rule_version,computed_at)
			values ($1,'fixture','stages',$2,0,$2,false,$3,1,now()) on conflict (date) do update set night_hours=excluded.night_hours, computed_at=now()`, wake, h, morningAt); e != nil {
			t.Fatal(e)
		}
	}
	for i, wake := range []string{"2026-12-03", "2026-12-04", "2026-12-05", "2026-12-06"} {
		save(wake, 7+float64(i)*0.25, health.NightCaptureComplete, true, "old-"+wake)
	}
	// Morning report delivered without today's night (its sleep is yesterday's).
	yesterday := 8.0
	oldSleep := health.MorningReportSleep{ReportDate: date, Date: "2026-12-06", Hours: &yesterday, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalFinal}
	snapshot := newSleepAnalysisSnapshot(oldSleep, "")
	data, _ := json.Marshal(map[string]any{"sleep": oldSleep, "sleep_analysis": snapshot, "decision": &health.DailyDecision{ID: "same", Mode: "moderate"}})
	key := "report:morning:" + date
	morning := &storage.ReportHistory{DeliveryKey: &key, Kind: "morning", LocalDate: date, Timezone: "UTC", Language: "en", PlainBody: "no night yet", Context: data, DecisionID: "same"}
	token, reserved, err := db.ReserveArchivedReport(ctx, morning)
	if err != nil || !reserved {
		t.Fatalf("morning reservation: %v %v", reserved, err)
	}
	if _, err = pool.Exec(ctx, `UPDATE report_history SET prepared_at=$2 WHERE id=$1`, morning.ID, morningAt); err != nil {
		t.Fatal(err)
	}
	attempt, err := db.ReserveReportAttempt(ctx, morning.ID, "html", morning.PlainBody, token)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.CompleteReportAttempt(ctx, attempt, "sent", "", nil); err != nil {
		t.Fatal(err)
	}
	if err = db.CompleteNotificationDelivery(ctx, key, token, "sent", ""); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		t.Helper()
		var n int
		if e := pool.QueryRow(ctx, `SELECT count(*) FROM inbox_items WHERE kind = 'sleep_update'`).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	cfg := Config{Lang: "en", Timezone: "UTC", DaytimeEnabled: true, DaytimeStartHour: 9, DaytimeEndHour: 21}
	b := &health.BriefingResponse{Date: date, DailyDecision: &health.DailyDecision{ID: "same", Mode: "moderate"}, Sleep: &health.SleepAnalysis{LatestDate: date, Nights: 7, TotalAvg: 7}}
	h := 5.61
	b.Sleep.LatestTotal = &h
	b.Sleep.Sources = []health.SleepSourceSummary{{Source: "fixture", Total: h, Core: h - 2, Deep: 1, REM: 1, Awake: 0.1}}
	load := func() (*health.BriefingResponse, error) { return b, nil }

	if db.HasNightForWakeDate(ctx, date) || db.RecordsNightsRegularly(ctx, date) {
		t.Fatal("no night today and only four recorded nights: not awaited, not regular")
	}
	for i := 0; i < 5; i++ {
		save(time.Date(2026, 11, 25+i, 0, 0, 0, 0, time.UTC).Format("2006-01-02"), 7, health.NightCaptureComplete, true, "hist"+string(rune('a'+i)))
	}
	if !db.RecordsNightsRegularly(ctx, date) {
		t.Fatal("nine of the last fourteen wake dates recorded is regular")
	}
	// 10:57: the partial night arrives.
	save(date, h, health.NightCapturePartial, false, "partial")
	if !db.HasNightForWakeDate(ctx, date) {
		t.Fatal("partial night is dated sleep evidence")
	}
	arrival := time.Date(2026, 12, 7, 10, 57, 0, 0, time.UTC)
	maybeFireDaytime(ctx, db, cfg, "", arrival, load)
	maybeFireDaytime(ctx, db, cfg, "", arrival.Add(time.Minute), load)
	if n := count(); n != 1 {
		t.Fatalf("partial night after a night-less report should publish one update: %d", n)
	}
	// After 12:00 the same night is complete, now with a recent-nights mean.
	save(date, h, health.NightCaptureComplete, false, "complete")
	noon := time.Date(2026, 12, 7, 12, 30, 0, 0, time.UTC)
	sleep, _, err := db.MorningReportEvidence(ctx, storage.AIConfig{}, "en", date, b)
	if err != nil || sleep.RecentRecordedMeanHours == nil || sleep.RecentRecordedNights < 2 {
		t.Fatalf("fixture must carry a recent comparison at completion: %+v %v", sleep, err)
	}
	maybeFireDaytime(ctx, db, cfg, "", noon, load)
	maybeFireDaytime(ctx, db, cfg, "", noon.Add(time.Hour), load)
	if n := count(); n != 1 {
		t.Fatalf("completion with unchanged observations must not send a second update: %d", n)
	}
}

func TestSleepAnalysisUpdateFormatFirstNightWithoutPreviousDuration(t *testing.T) {
	cur := 5.61
	zero := 0.0
	for name, prev := range map[string]health.MorningReportSleep{
		"nil hours":  {Date: "2026-12-07"},
		"zero hours": {Date: "2026-12-07", Hours: &zero},
	} {
		c := &sleepAnalysisUpdate{
			previous: sleepAnalysisSnapshot{Sleep: prev},
			current:  sleepAnalysisSnapshot{Text: "text", Sleep: health.MorningReportSleep{Date: "2026-12-07", Hours: &cur}},
		}
		msg := formatSleepAnalysisUpdate(c, "en")
		if strings.Contains(msg, "→") || !strings.Contains(msg, formatSleepDuration(cur, "en")) {
			t.Errorf("%s: want the new total and no before value: %q", name, msg)
		}
	}
}

func TestMaterialSleepCorrectionIsDeliveredOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	admin, err := testdb.NewPool(ctx, testdb.DSN(t), "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := testdb.SchemaName("sleep_analysis_once")
	if err = testdb.CreateSchema(ctx, admin, schema); err != nil {
		t.Fatal(err)
	}
	defer testdb.DropSchema(context.Background(), admin, schema)
	pool, err := testdb.NewPool(ctx, testdb.DSN(t), schema)
	if err != nil {
		t.Fatal(err)
	}
	db := storage.NewFromPool(pool)
	defer db.Close()
	for _, ensure := range []func() error{db.EnsureAllTables, func() error { return db.EnsureReportHistoryTablesContext(ctx) }, func() error { return db.MigrateSchemaContractContext(ctx) }, func() error { return db.EnsureProactiveEventsTableContext(ctx) }, func() error { return db.EnsureCompletedNightSleepTableContext(ctx) }} {
		if err = ensure(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = pool.Exec(ctx, `ALTER TABLE metric_points ADD COLUMN IF NOT EXISTS quality TEXT NOT NULL DEFAULT 'ok', ADD COLUMN IF NOT EXISTS received_at TIMESTAMPTZ NOT NULL DEFAULT now()`); err != nil {
		t.Fatal(err)
	}
	morningAt := time.Date(2026, 12, 7, 10, 30, 0, 0, time.UTC)
	date := morningAt.Format("2006-01-02")
	save := func(wake string, h float64, capture string, hash string) {
		t.Helper()
		n := health.CompletedNightSleep{WakeDate: wake, DurationHours: h, Source: "fixture", SourceEpoch: "fixture", InputHash: hash, AlgorithmVersion: "v1", CaptureCompleteness: capture, DurationAssessment: health.NightDurationPlausible, FinalizationState: health.NightFinalProvisional, ClaimEligibility: health.NightClaimIneligible, ObservedAt: morningAt}
		if capture == health.NightCaptureComplete && wake != date {
			n.FinalizationState, n.ClaimEligibility, n.FinalizedAt = health.NightFinalFinal, health.NightClaimEligible, &morningAt
		}
		if e := db.SaveCompletedNightSleep(ctx, n, nil); e != nil {
			t.Fatal(e)
		}
	}
	for i, wake := range []string{"2026-12-03", "2026-12-04", "2026-12-05", "2026-12-06"} {
		save(wake, 7+float64(i)*0.25, health.NightCaptureComplete, "old-"+wake)
	}
	// The morning report carried a partial duration of today's night.
	partial := 5.0
	oldSleep := health.MorningReportSleep{ReportDate: date, Date: date, Hours: &partial, Capture: health.NightCapturePartial, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional}
	snapshot := newSleepAnalysisSnapshot(oldSleep, "")
	data, _ := json.Marshal(map[string]any{"sleep": oldSleep, "sleep_analysis": snapshot, "decision": &health.DailyDecision{ID: "same", Mode: "moderate"}})
	key := "report:morning:" + date
	morning := &storage.ReportHistory{DeliveryKey: &key, Kind: "morning", LocalDate: date, Timezone: "UTC", Language: "en", PlainBody: "partial night", Context: data, DecisionID: "same"}
	token, reserved, err := db.ReserveArchivedReport(ctx, morning)
	if err != nil || !reserved {
		t.Fatalf("morning reservation: %v %v", reserved, err)
	}
	if _, err = pool.Exec(ctx, `UPDATE report_history SET prepared_at=$2 WHERE id=$1`, morning.ID, morningAt); err != nil {
		t.Fatal(err)
	}
	attempt, err := db.ReserveReportAttempt(ctx, morning.ID, "html", morning.PlainBody, token)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.CompleteReportAttempt(ctx, attempt, "sent", "", nil); err != nil {
		t.Fatal(err)
	}
	if err = db.CompleteNotificationDelivery(ctx, key, token, "sent", ""); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		t.Helper()
		var n int
		if e := pool.QueryRow(ctx, `SELECT count(*) FROM inbox_items WHERE kind = 'sleep_update'`).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	cfg := Config{Lang: "en", Timezone: "UTC", DaytimeEnabled: true, DaytimeStartHour: 9, DaytimeEndHour: 21}
	b := &health.BriefingResponse{Date: date, DailyDecision: &health.DailyDecision{ID: "same", Mode: "moderate"}, Sleep: &health.SleepAnalysis{LatestDate: date, Nights: 7, TotalAvg: 7}}
	h := 6.5
	b.Sleep.LatestTotal = &h
	b.Sleep.Sources = []health.SleepSourceSummary{{Source: "fixture", Total: h, Core: h - 2, Deep: 1, REM: 1, Awake: 0.1}}
	load := func() (*health.BriefingResponse, error) { return b, nil }
	// Completion changes the duration materially (5.0 -> 6.5 h).
	save(date, h, health.NightCaptureComplete, "complete")
	sleep, _, err := db.MorningReportEvidence(ctx, storage.AIConfig{}, "en", date, b)
	if err != nil || sleep.RecentRecordedMeanHours == nil {
		t.Fatalf("fixture must carry a recent comparison: %+v %v", sleep, err)
	}
	noon := time.Date(2026, 12, 7, 12, 30, 0, 0, time.UTC)
	maybeFireDaytime(ctx, db, cfg, "", noon, load)
	if n := count(); n != 1 {
		t.Fatalf("material correction should publish once: %d", n)
	}
	for _, later := range []time.Duration{time.Hour, 2 * time.Hour, 3 * time.Hour} {
		maybeFireDaytime(ctx, db, cfg, "", noon.Add(later), load)
	}
	if n := count(); n != 1 {
		t.Fatalf("unchanged ticks after the cooldown repeated the correction: %d", n)
	}
}

// AI sleep prose for a partial night, and its regeneration when the night
// completes, never reaches the sleep-update decision: the identity follows the
// recorded observations only, and the preliminary update text stays server-made.
func TestPartialNightProseAndRegenerationDoNotCreateSleepUpdate(t *testing.T) {
	hours, deep, core := 5.61, 50, 200
	old := 8.07
	night := health.MorningReportSleep{ReportDate: "2026-12-07", Date: "2026-12-07", Hours: &hours, Capture: health.NightCapturePartial, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional,
		Episode: &health.MorningSleepEpisode{StageStatus: "recorded", AsleepMinutes: 337, DeepMinutes: &deep, CoreMinutes: &core}}
	nightless := health.MorningReportSleep{ReportDate: "2026-12-07", Date: "2026-12-06", Hours: &old, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible}
	first := preliminaryFirstNight(nightless, night, "2026-12-07", "en")
	if first == nil || first.Source != "server" {
		t.Fatalf("preliminary update stays server-written: %+v", first)
	}
	complete := night
	complete.Capture = health.NightCaptureComplete
	if newSleepAnalysisSnapshot(complete, "regenerated model text").Identity != first.Identity || newSleepAnalysisSnapshot(complete, "other text").Identity != first.Identity {
		t.Fatal("partial to complete with a regenerated text must keep the analysis identity")
	}
}
