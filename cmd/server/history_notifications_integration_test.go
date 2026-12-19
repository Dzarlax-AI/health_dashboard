package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"health-receiver/internal/apnspush"
	"health-receiver/internal/health"
	"health-receiver/internal/metriccontract"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

// noonEtcZone returns an Etc/GMT zone whose local hour is close to noon, so
// the morning report is past its cap and due.
func noonEtcZone(t *testing.T) string {
	t.Helper()
	offset := 12 - time.Now().UTC().Hour()
	if offset > 12 {
		offset -= 24
	}
	if offset < -11 {
		offset += 24
	}
	switch {
	case offset > 0:
		return fmt.Sprintf("Etc/GMT-%d", offset)
	case offset < 0:
		return fmt.Sprintf("Etc/GMT+%d", -offset)
	}
	return "UTC"
}

type notificationState struct {
	reports, inbox, notificationDeliveries int
	push                                   string
}

func readNotificationState(t *testing.T, ctx context.Context, pool *pgxpool.Pool) notificationState {
	t.Helper()
	var s notificationState
	if err := pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM report_history),(SELECT COUNT(*) FROM inbox_items),
		(SELECT COUNT(*) FROM notification_deliveries),
		COALESCE((SELECT string_agg(delivery_key||'='||state, ',' ORDER BY delivery_key) FROM push_deliveries),'')`).
		Scan(&s.reports, &s.inbox, &s.notificationDeliveries, &s.push); err != nil {
		t.Fatal(err)
	}
	return s
}

// Plan §3.6 (A3): a history upload creates no report, Inbox item or push
// delivery for past dates and triggers nothing today beyond what an ordinary
// sync at the same moment would. The history receipt goes through the
// production handler wiring (newIngestHandler) with a fake APNs transport,
// while today's morning report is still unsent and a push is pending. The
// ordinary sync that follows proves the harness would observe the report,
// Inbox and APNs actions if the history receipt had triggered them.
func TestHistoryUploadTriggersNoNotifications(t *testing.T) {
	t.Setenv("APNS_PUSH_ENABLED", "")
	db, pool, schema, cleanup := setupServerInboxTestDB(t, "srv_history_notify")
	defer cleanup()
	ctx := context.Background()
	tz := noonEtcZone(t)
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	today := time.Now().In(loc).Format("2006-01-02")
	yesterday := time.Now().In(loc).AddDate(0, 0, -1).Format("2006-01-02")
	if err := db.SaveSettings(map[string]string{
		"timezone":                     tz,
		"report_lang":                  "en",
		"report_morning_weekday":       "5",
		"report_morning_weekend":       "5",
		storage.SettingAPNSPushEnabled: "true",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertPushDevice(ctx, storage.UpsertPushDeviceInput{
		DeviceID:             [16]byte{9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 1, 2, 3, 4, 5, 6},
		APNsToken:            strings.Repeat("b", 64),
		APNsEnv:              storage.PushEnvProduction,
		BundleID:             apnspush.DefaultTopic,
		Locale:               "en",
		InboxContractVersion: storage.InboxContractV2,
	}); err != nil {
		t.Fatal(err)
	}
	// An already pending push: yesterday's report card, not yet delivered.
	key := "report:morning:" + yesterday
	if _, _, err := db.PublishMorningReportToInbox(ctx, &storage.ReportHistory{DeliveryKey: &key, Kind: "morning",
		LocalDate: yesterday, Timezone: tz, Language: "en", PlainBody: "Yesterday"}, false); err != nil {
		t.Fatal(err)
	}
	before := readNotificationState(t, ctx, pool)
	if !strings.Contains(before.push, "=pending") {
		t.Fatalf("fixture has no pending push: %+v", before)
	}
	if morningReportDoneForLifecycle(db, today) {
		t.Fatal("fixture: today's report must be unsent")
	}

	mgr := tenants.New(nil, "")
	if err := mgr.SetLegacyMode(db, "history-test-key", ""); err != nil {
		t.Fatal(err)
	}
	transport := &noopAPNsTransport{}
	var sendMu sync.Mutex
	trigger := makeMorningTrigger(ctx, db, &sendMu, &tenants.Manager{}, nil, schema, storage.NotifyConfig{MorningCapHour: 6}, transport)
	var refreshes, reports atomic.Int32
	reportDone := make(chan struct{}, 4)
	refreshed := make(chan []string, 8)
	ingest := newIngestHandler(mgr, func(*storage.DB) (func([]string, bool), func()) {
		return func(dates []string, _ bool) {
				refreshes.Add(1)
				refreshed <- dates
			}, func() {
				reports.Add(1)
				trigger()
				reportDone <- struct{}{}
			}
	}, health.HRZones{})
	mux := http.NewServeMux()
	ingest.Register(mux)
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = ingest.Shutdown(shutdownCtx)
	}()
	post := func(body string, headers map[string]string) {
		req := httptest.NewRequest(http.MethodPost, "/health", strings.NewReader(body))
		req.Header.Set("X-API-Key", "history-test-key")
		req.Header.Set(metriccontract.Header, "2")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		select {
		case <-refreshed:
		case <-time.After(10 * time.Second):
			t.Fatal("upload was not refreshed")
		}
	}

	// History: a past night (minimal sleep package) in a one-chunk session.
	wakeDay := time.Date(2022, 3, 1, 0, 0, 0, 0, loc)
	start, end := wakeDay.Add(-12*time.Hour), wakeDay.Add(12*time.Hour)
	metricDate := wakeDay.Add(5 * time.Hour).Format("2006-01-02 15:04:05 -0700")
	window := fmt.Sprintf(`"covered_interval_start":%q,"covered_interval_end":%q`, start.Format(time.RFC3339), end.Format(time.RFC3339))
	history := `{"data":{"metrics":[{"name":"night_sleep_total","units":"hr","data":[{"date":"` + metricDate + `","source":"Watch","qty":7}]}],` +
		`"night_sleep_coverage":[{"wake_date":"2022-03-01","metric_date":"` + metricDate + `","source":"Watch","source_epoch":"e1","capture_completeness":"complete","sync_generation":"h1",` + window + `}],` +
		`"sleep_period_coverage":[{"wake_date":"2022-03-01","source_epoch":"e1","capture_completeness":"complete","sync_generation":"h1",` + window + `}],` +
		fmt.Sprintf(`"completed_sleep_episodes":[{"wake_date":"2022-03-01","source":"Watch","source_epoch":"e1","sync_generation":"h1","start":%q,"end":%q}]}}`,
			wakeDay.Add(-2*time.Hour).Format(time.RFC3339), wakeDay.Add(5*time.Hour).Format(time.RFC3339))
	post(history, map[string]string{"X-Sync-Kind": "history", "X-Sync-Session": "h", "X-Sync-Session-Total": "1", "X-Sync-Chunk": "0"})
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var open int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM health_records WHERE processing_status<>'complete'`).Scan(&open); err != nil {
			t.Fatal(err)
		}
		if open == 0 {
			break
		}
		if time.Now().Add(20 * time.Millisecond).After(deadline) {
			t.Fatalf("%d workout receipts still open", open)
		}
	}
	time.Sleep(300 * time.Millisecond) // a wrongly dispatched report would run now
	after := readNotificationState(t, ctx, pool)
	if reports.Load() != 0 || transport.calls.Load() != 0 || after != before {
		t.Fatalf("history upload triggered notifications: reports=%d transport=%d before=%+v after=%+v",
			reports.Load(), transport.calls.Load(), before, after)
	}
	var pastItems int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM inbox_items WHERE local_date < $1`, yesterday).Scan(&pastItems); err != nil || pastItems != 0 {
		t.Fatalf("past-dated inbox items = %d (%v)", pastItems, err)
	}

	// An ordinary sync at the same moment does run the morning trigger.
	post(`{"data":{"metrics":[{"name":"step_count","units":"count","grain":"hour_sum","data":[{"date":"`+time.Now().In(loc).Format("2006-01-02")+` 09:00:00 `+time.Now().In(loc).Format("-0700")+`","source":"Watch","qty":300}]}]}}`, nil)
	select {
	case <-reportDone:
	case <-time.After(30 * time.Second):
		t.Fatal("ordinary sync did not run the morning trigger")
	}
	regular := readNotificationState(t, ctx, pool)
	if reports.Load() != 1 || regular.reports <= before.reports || regular.inbox <= before.inbox || transport.calls.Load() == 0 {
		t.Fatalf("harness did not observe the ordinary sync's actions: reports=%d transport=%d state=%+v",
			reports.Load(), transport.calls.Load(), regular)
	}
	if refreshes.Load() != 2 {
		t.Fatalf("refreshes = %d, want 2", refreshes.Load())
	}
}

// Workout receipts have no downstream refresh: /health/workouts stores the
// receipt and the workout rows and calls neither the post-ingest refresh nor
// the morning trigger, with or without X-Sync-Kind: history. A history
// workout upload therefore needs no marker, and this pins that no
// notification path is ever attached to it. The same harness observes the
// report, Inbox and APNs actions of an ordinary /health sync as a control.
func TestWorkoutUploadTriggersNoNotifications(t *testing.T) {
	t.Setenv("APNS_PUSH_ENABLED", "")
	db, pool, schema, cleanup := setupServerInboxTestDB(t, "srv_workout_notify")
	defer cleanup()
	ctx := context.Background()
	tz := noonEtcZone(t)
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	today := time.Now().In(loc).Format("2006-01-02")
	yesterday := time.Now().In(loc).AddDate(0, 0, -1).Format("2006-01-02")
	if err := db.SaveSettings(map[string]string{
		"timezone":                     tz,
		"report_lang":                  "en",
		"report_morning_weekday":       "5",
		"report_morning_weekend":       "5",
		storage.SettingAPNSPushEnabled: "true",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertPushDevice(ctx, storage.UpsertPushDeviceInput{
		DeviceID:             [16]byte{9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 1, 2, 3, 4, 5, 7},
		APNsToken:            strings.Repeat("c", 64),
		APNsEnv:              storage.PushEnvProduction,
		BundleID:             apnspush.DefaultTopic,
		Locale:               "en",
		InboxContractVersion: storage.InboxContractV2,
	}); err != nil {
		t.Fatal(err)
	}
	key := "report:morning:" + yesterday
	if _, _, err := db.PublishMorningReportToInbox(ctx, &storage.ReportHistory{DeliveryKey: &key, Kind: "morning",
		LocalDate: yesterday, Timezone: tz, Language: "en", PlainBody: "Yesterday"}, false); err != nil {
		t.Fatal(err)
	}
	before := readNotificationState(t, ctx, pool)
	if morningReportDoneForLifecycle(db, today) {
		t.Fatal("fixture: today's report must be unsent")
	}

	mgr := tenants.New(nil, "")
	if err := mgr.SetLegacyMode(db, "workout-test-key", ""); err != nil {
		t.Fatal(err)
	}
	transport := &noopAPNsTransport{}
	var sendMu sync.Mutex
	trigger := makeMorningTrigger(ctx, db, &sendMu, &tenants.Manager{}, nil, schema, storage.NotifyConfig{MorningCapHour: 6}, transport)
	var refreshes, reports atomic.Int32
	reportDone := make(chan struct{}, 4)
	ingest := newIngestHandler(mgr, func(*storage.DB) (func([]string, bool), func()) {
		return func([]string, bool) { refreshes.Add(1) }, func() {
			reports.Add(1)
			trigger()
			reportDone <- struct{}{}
		}
	}, health.HRZones{})
	mux := http.NewServeMux()
	ingest.Register(mux)
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = ingest.Shutdown(shutdownCtx)
	}()
	post := func(path, body string, headers map[string]string) {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("X-API-Key", "workout-test-key")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK || (path == "/health/workouts" && !strings.Contains(w.Body.String(), `"ingested":1`)) {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
	}
	workout := func(id string, at time.Time) string {
		stamp := func(v time.Time) string { return v.Format("2006-01-02 15:04:05 -0700") }
		return `{"data":{"workouts":[{"id":"` + id + `","name":"Running","start":"` + stamp(at) + `","end":"` +
			stamp(at.Add(30*time.Minute)) + `","duration":1800}]}}`
	}
	post("/health/workouts", workout("w-history", time.Date(2022, 3, 1, 8, 0, 0, 0, loc)),
		map[string]string{"X-Sync-Kind": "history", "X-Sync-Session": "w", "X-Sync-Session-Total": "1", "X-Sync-Chunk": "0"})
	post("/health/workouts", workout("w-plain", time.Date(2022, 3, 2, 8, 0, 0, 0, loc)), nil)
	post("/health/workouts", workout("w-today", time.Now().In(loc).Add(-2*time.Hour)), nil)
	select {
	case <-db.InsightUpdates():
	case <-time.After(10 * time.Second):
		t.Fatal("no wake for the Today worker after workout upload")
	}
	time.Sleep(300 * time.Millisecond) // a wrongly dispatched report would run now
	after := readNotificationState(t, ctx, pool)
	if refreshes.Load() != 0 || reports.Load() != 0 || transport.calls.Load() != 0 || after != before {
		t.Fatalf("workout upload triggered downstream work: refreshes=%d reports=%d transport=%d before=%+v after=%+v",
			refreshes.Load(), reports.Load(), transport.calls.Load(), before, after)
	}
	var stored int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM workouts WHERE external_id IN ('w-history','w-plain','w-today')`).Scan(&stored); err != nil || stored != 3 {
		t.Fatalf("stored workouts = %d (%v)", stored, err)
	}

	// Control: an ordinary /health sync in the same harness does run the trigger.
	post("/health", `{"data":{"metrics":[{"name":"step_count","units":"count","grain":"hour_sum","data":[{"date":"`+time.Now().In(loc).Format("2006-01-02")+` 09:00:00 `+time.Now().In(loc).Format("-0700")+`","source":"Watch","qty":300}]}]}}`,
		map[string]string{metriccontract.Header: "2"})
	select {
	case <-reportDone:
	case <-time.After(30 * time.Second):
		t.Fatal("control sync did not run the morning trigger")
	}
}
