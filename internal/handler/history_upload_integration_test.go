package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"health-receiver/internal/ctxdb"
	"health-receiver/internal/health"
	"health-receiver/internal/metriccontract"
	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

// Plan 2026-12-09 readiness v5 night reconstruction, unit A3: server side of
// the deep, chunked history upload.

func historyFixture(t *testing.T, prefix string) (context.Context, *storage.DB, *pgxpool.Pool) {
	t.Helper()
	t.Setenv("REPORT_TZ", "")
	ctx := context.Background()
	dsn := testdb.DSN(t)
	admin, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := testdb.SchemaName(prefix)
	if err := testdb.CreateSchema(ctx, admin, schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := testdb.DropSchema(ctx, admin, schema); err != nil {
			t.Error(err)
		}
	})
	pool, err := testdb.NewPool(ctx, dsn, schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := storage.NewFromPool(pool)
	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		t.Fatal(err)
	}
	return ctx, db, pool
}

func addDays(date string, days int) string {
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		panic(err)
	}
	return d.AddDate(0, 0, days).Format("2006-01-02")
}

func dateRange(from string, days int) []string {
	out := make([]string, days)
	for i := range out {
		out[i] = addDays(from, i)
	}
	return out
}

// minimalHistorySleepPackage is the history sleep package of plan §3.5:
// night_sleep_total with its night_sleep_coverage, sleep_period_coverage and
// completed_sleep_episodes of the same dates; no stage points or summaries.
func minimalHistorySleepPackage(wakes []string, generation string, hours float64) string {
	var points, nights, periods, episodes []string
	for _, wake := range wakes {
		d, _ := time.Parse("2006-01-02", wake)
		metricDate := wake + " 05:00:00 +0000"
		points = append(points, fmt.Sprintf(`{"date":%q,"source":"Watch","qty":%g}`, metricDate, hours))
		nights = append(nights, fmt.Sprintf(`{"wake_date":%q,"metric_date":%q,"source":"Watch","source_epoch":"e1","capture_completeness":"complete","sync_generation":%q,"covered_interval_start":%q,"covered_interval_end":%q}`,
			wake, metricDate, generation, d.Add(-12*time.Hour).Format(time.RFC3339), d.Add(12*time.Hour).Format(time.RFC3339)))
		periods = append(periods, periodJSONGen(wake, generation))
		end := d.Add(5 * time.Hour)
		episodes = append(episodes, fmt.Sprintf(`{"wake_date":%q,"source":"Watch","source_epoch":"e1","sync_generation":%q,"start":%q,"end":%q}`,
			wake, generation, end.Add(-time.Duration(hours*float64(time.Hour))).Format(time.RFC3339), end.Format(time.RFC3339)))
	}
	return `{"data":{"metrics":[{"name":"night_sleep_total","units":"hr","data":[` + strings.Join(points, ",") + `]}],` +
		`"night_sleep_coverage":[` + strings.Join(nights, ",") + `],` +
		`"sleep_period_coverage":[` + strings.Join(periods, ",") + `],` +
		`"completed_sleep_episodes":[` + strings.Join(episodes, ",") + `]}}`
}

// historyHandler is a real handler (real cache refresh and balance drain)
// whose downstream callbacks only record what they were asked to do.
type historyCalls struct {
	mu      sync.Mutex
	regular [][]string
	history [][]string
}

func newHistoryHandler(calls *historyCalls) *Handler {
	h := New(nil, func(_ *storage.DB, dates []string, _ bool) {
		calls.mu.Lock()
		calls.regular = append(calls.regular, append([]string(nil), dates...))
		calls.mu.Unlock()
	}, health.HRZones{})
	h.SetHistoryRefresh(func(_ *storage.DB, dates []string, _ bool) {
		calls.mu.Lock()
		calls.history = append(calls.history, append([]string(nil), dates...))
		calls.mu.Unlock()
	})
	h.replayGrace = 0
	return h
}

func insertReceipt(t *testing.T, db *storage.DB, body, kind string) int64 {
	t.Helper()
	id, err := db.InsertRaw(storage.Record{ContentType: "application/json; metrics-contract=2", Payload: body, PendingProcessing: true, ProcessingKind: kind})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func receiptStatus(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id int64) (string, string) {
	t.Helper()
	var status string
	var message *string
	if err := pool.QueryRow(ctx, `SELECT processing_status,processing_error FROM health_records WHERE id=$1`, id).Scan(&status, &message); err != nil {
		t.Fatal(err)
	}
	if message == nil {
		return status, ""
	}
	return status, *message
}

// sleepState dumps every table the history upload writes, in a stable order,
// so two schemas can be compared for equality with a clean rebuild.
func sleepState(t *testing.T, ctx context.Context, pool *pgxpool.Pool) string {
	t.Helper()
	var b strings.Builder
	for _, query := range []string{
		`SELECT wake_date||'|'||input_hash FROM sleep_period_coverage ORDER BY wake_date`,
		`SELECT episode_id||'|'||wake_date FROM completed_sleep_episode ORDER BY episode_id`,
		`SELECT wake_date||'|'||source||'|'||input_hash||'|'||duration_hours::text FROM completed_night_sleep ORDER BY wake_date`,
		`SELECT wake_date||'|'||state||'|'||input_hash||'|'||COALESCE(balance_hours::text,'null')||'|'||measured_periods::text||'|'||periods::text FROM sleep_duration_balance_snapshot ORDER BY wake_date`,
		`SELECT metric_name||'|'||date||'|'||source||'|'||qty::text FROM metric_points ORDER BY metric_name,date,source`,
		`SELECT hour||'|'||metric_name||'|'||source||'|'||avg_val::text||'|'||max_val::text||'|'||sample_count::text FROM hourly_metrics ORDER BY hour,metric_name,source`,
		`SELECT date||'|'||COALESCE(sleep_total::text,'null')||'|'||COALESCE(steps::text,'null') FROM daily_scores ORDER BY date`,
	} {
		rows, err := pool.Query(ctx, query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
		rows.Close()
		b.WriteString("--\n")
	}
	return b.String()
}

// cleanRebuild is the independent reference of a scenario. It does not run
// the handler's incremental pipeline or the balance journal: on a fresh
// schema it stores the final packages directly through the storage writers
// (points, night commitments and the direct period writer), rebuilds every
// aggregate date in one pass, and computes every balance snapshot from the
// first final period through the latest coverage from the final periods.
func cleanRebuild(t *testing.T, packages []string) string {
	t.Helper()
	ctx, db, pool := historyFixture(t, "history_clean")
	var pointDates, wakes []string
	for _, body := range packages {
		parsed, err := parseMetricPayload([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		id := insertReceipt(t, db, body, historyProcessingKind)
		_, dates, err := db.InsertAcceptedPointsWithDates(id, parsed.Points, parsed.NightSleepCoverage)
		if err != nil {
			t.Fatal(err)
		}
		pointDates = append(pointDates, dates...)
		for _, period := range parsed.SleepPeriodCoverage {
			if _, err := db.ApplySleepPeriodSnapshot(ctx, period, parsed.CompletedSleepEpisodes[period.WakeDate]); err != nil {
				t.Fatal(err)
			}
			wakes = append(wakes, period.WakeDate)
		}
	}
	if err := db.RefreshChangedCache(ctx, uniqueSorted(pointDates)); err != nil {
		t.Fatal(err)
	}
	if len(wakes) != 0 {
		through, err := db.LatestSleepPeriodCoverageDate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for date := uniqueSorted(wakes)[0]; date <= through; date = addDays(date, 1) {
			if _, err := db.ReconcileSleepDurationBalance(ctx, date, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	return sleepState(t, ctx, pool)
}

func uniqueSorted(dates []string) []string {
	set := map[string]bool{}
	for _, date := range dates {
		set[date] = true
	}
	return sortedKeys(set)
}

// drainCacheJournal does what the coordinator's cache stage does with the
// durable cache-dirty journal: rebuild every dirty date and complete the
// captured generations. History dates reach the coordinator not-ready, so a
// scenario must drain the journal before it is compared with the reference.
func drainCacheJournal(t *testing.T, ctx context.Context, db *storage.DB) {
	t.Helper()
	captured, err := db.CaptureCacheDirty(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	dates := make([]string, 0, len(captured))
	for date := range captured {
		dates = append(dates, date)
	}
	if err := db.RefreshChangedCache(ctx, uniqueSorted(dates)); err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteCacheDirty(ctx, captured); err != nil {
		t.Fatal(err)
	}
	if left, err := db.CaptureCacheDirty(ctx, nil); err != nil || len(left) != 0 {
		t.Fatalf("cache journal not drained: %v (%v)", left, err)
	}
}

func pendingAndJournal(t *testing.T, ctx context.Context, db *storage.DB) *storage.IngestReceiptStatus {
	t.Helper()
	status, err := db.GetIngestReceiptStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

// The minimal history package is accepted as-is over the v2 contract, its
// receipt carries the history marker, the response confirms the marker and
// the sleep package, and only night_sleep_total reaches metric_points.
func TestHistoryMinimalSleepPackageAcceptedAsIs(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_minimal")
	calls := &historyCalls{}
	h := newHistoryHandler(calls)
	wakes := dateRange("2022-03-01", 3)
	body := minimalHistorySleepPackage(wakes, "h1", 7)

	req := httptest.NewRequest(http.MethodPost, "/health", strings.NewReader(body))
	req.Header.Set(metriccontract.Header, "2")
	req.Header.Set(hdrSyncKind, "history")
	req = req.WithContext(ctxdb.WithDB(req.Context(), db, "test"))
	w := httptest.NewRecorder()
	h.health(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var response struct {
		ID           int64              `json:"id"`
		SyncKind     string             `json:"sync_kind"`
		SleepPackage sleepPackageResult `json:"sleep_package"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.SyncKind != "history" || response.SleepPackage.Status != "accepted" || strings.Join(response.SleepPackage.Dates, ",") != strings.Join(wakes, ",") {
		t.Fatalf("response = %s", w.Body.String())
	}
	if err := h.waitForIngestJobs(ctx); err != nil {
		t.Fatal(err)
	}
	var kind, contentType string
	if err := pool.QueryRow(ctx, `SELECT processing_kind,content_type FROM health_records WHERE id=$1`, response.ID).Scan(&kind, &contentType); err != nil {
		t.Fatal(err)
	}
	if kind != historyProcessingKind || contentType != "application/json; metrics-contract=2" {
		t.Fatalf("receipt kind=%q content_type=%q", kind, contentType)
	}
	if status, message := receiptStatus(t, ctx, pool, response.ID); status != "complete" || message != "" {
		t.Fatalf("receipt %s %q", status, message)
	}
	var metrics []string
	rows, err := pool.Query(ctx, `SELECT DISTINCT metric_name FROM metric_points ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		_ = rows.Scan(&name)
		metrics = append(metrics, name)
	}
	rows.Close()
	if strings.Join(metrics, ",") != "night_sleep_total" {
		t.Fatalf("written metrics = %v", metrics)
	}
	var nights, periods, episodes, snapshots int
	if err := pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM completed_night_sleep),(SELECT COUNT(*) FROM sleep_period_coverage),
		(SELECT COUNT(*) FROM completed_sleep_episode),(SELECT COUNT(*) FROM sleep_duration_balance_snapshot)`).Scan(&nights, &periods, &episodes, &snapshots); err != nil {
		t.Fatal(err)
	}
	if nights != 3 || periods != 3 || episodes != 3 || snapshots != 3 {
		t.Fatalf("nights=%d periods=%d episodes=%d snapshots=%d", nights, periods, episodes, snapshots)
	}
	calls.mu.Lock()
	defer calls.mu.Unlock()
	if len(calls.regular) != 0 || len(calls.history) != 1 {
		t.Fatalf("history receipt notified regular=%v history=%v", calls.regular, calls.history)
	}
}

// A v2 package with the history marker keeps the hour_sum grain of an
// ordinary v2 receipt, on first ingest and on replay: the same observation
// under another nonzero offset merges into the stored row instead of
// becoming a duplicate.
func TestHistoryMarkerKeepsV2GrainOnIngestAndReplay(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_grain")
	h := newHistoryHandler(&historyCalls{})
	post := func(body string, history bool) int64 {
		req := httptest.NewRequest(http.MethodPost, "/health", strings.NewReader(body))
		req.Header.Set(metriccontract.Header, "2")
		if history {
			req.Header.Set(hdrSyncKind, "history")
		}
		req = req.WithContext(ctxdb.WithDB(req.Context(), db, "test"))
		w := httptest.NewRecorder()
		h.health(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		var response struct{ ID int64 }
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if err := h.waitForIngestJobs(ctx); err != nil {
			t.Fatal(err)
		}
		return response.ID
	}
	steps := func(date string) string {
		return `{"data":{"metrics":[{"name":"step_count","units":"count","grain":"hour_sum","data":[{"date":"` + date + `","source":"Watch","qty":120}]}]}}`
	}
	post(steps("2022-03-01 10:00:00 +0100"), false)
	historyID := post(steps("2022-03-01 11:00:00 +0200"), true)
	grain := func(id int64) string {
		var g string
		if err := pool.QueryRow(ctx, `SELECT CASE WHEN content_type IN ('apple-health-import','apple-health-import; catalog=1') THEN 'archive_sample'
			WHEN content_type='application/json; metrics-contract=2' THEN 'hour_sum' ELSE 'legacy_live' END FROM health_records WHERE id=$1`, id).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	countRows := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM metric_points WHERE metric_name='step_count'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if grain(historyID) != "hour_sum" || countRows() != 1 {
		t.Fatalf("first ingest: grain=%s rows=%d", grain(historyID), countRows())
	}
	// Replay the history receipt as the pending replay would.
	if _, err := pool.Exec(ctx, `UPDATE health_records SET processing_status='pending', received_at=NOW()-interval '1 hour' WHERE id=$1`, historyID); err != nil {
		t.Fatal(err)
	}
	if n := h.replayPending(ctx, db); n != 1 {
		t.Fatalf("replayed %d records", n)
	}
	if err := h.waitForIngestJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if status, _ := receiptStatus(t, ctx, pool, historyID); status != "complete" || grain(historyID) != "hour_sum" || countRows() != 1 {
		t.Fatalf("replay: status=%s grain=%s rows=%d", status, grain(historyID), countRows())
	}
}

// A transient period write failure leaves the receipt pending with the
// affected dates; the replay re-applies it and the result equals a clean
// ingest. The admin counter reports the pending receipt meanwhile.
func TestSleepPeriodWriteFailureLeavesReceiptPending(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_pending")
	wakes := dateRange("2022-03-01", 4)
	body := minimalHistorySleepPackage(wakes, "h1", 7)
	h := newHistoryHandler(&historyCalls{})
	var failures atomic.Int32
	restore := storage.SetSleepPeriodCommitHookForTest(func(wake string) error {
		if wake == wakes[2] {
			failures.Add(1)
			return errors.New("injected period write failure")
		}
		return nil
	})
	id := insertReceipt(t, db, body, historyProcessingKind)
	h.processRecordJob(db, id, []byte(body), historyProcessingKind, syncPart{}, false)()
	restore()
	status, message := receiptStatus(t, ctx, pool, id)
	if failures.Load() != 1 || status != "pending" || !strings.HasPrefix(message, sleepPeriodWriteFailedPrefix+" dates="+wakes[2]) {
		t.Fatalf("after failure: status=%s message=%q failures=%d", status, message, failures.Load())
	}
	if counters := pendingAndJournal(t, ctx, db); counters.Pending != 1 || counters.PendingSleepPeriod != 1 {
		t.Fatalf("admin counters = %+v", counters)
	}
	if _, err := pool.Exec(ctx, `UPDATE health_records SET received_at=NOW()-interval '1 hour' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if n := h.replayPending(ctx, db); n != 1 {
		t.Fatalf("replayed %d records", n)
	}
	if err := h.waitForIngestJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if status, message := receiptStatus(t, ctx, pool, id); status != "complete" || message != "" {
		t.Fatalf("after replay: %s %q", status, message)
	}
	if counters := pendingAndJournal(t, ctx, db); counters.Pending != 0 || counters.PendingSleepPeriod != 0 || counters.SleepBalanceDirtyDates != 0 {
		t.Fatalf("admin counters after replay = %+v", counters)
	}
	drainCacheJournal(t, ctx, db)
	if got, want := sleepState(t, ctx, pool), cleanRebuild(t, []string{body}); got != want {
		t.Fatalf("state after replay differs from clean rebuild:\n got:\n%s\nwant:\n%s", got, want)
	}
}

// An invalid episode makes the parser drop the package's coverage. The
// receipt records the rejection with its dates (complete, never silently
// clean), the immediate response reports it, a resend gets the same answer,
// and the admin counter counts it. A period outside the tenant noon window
// is rejected by the writer's validation the same way.
func TestInvalidSleepPackageIsRecordedWithDates(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_rejected")
	h := newHistoryHandler(&historyCalls{})
	wakes := dateRange("2022-03-01", 2)
	good := minimalHistorySleepPackage(wakes, "h1", 7)
	// The second episode names another sync generation than its period.
	bad := strings.Replace(good, `"sync_generation":"h1","start"`, `"sync_generation":"other","start"`, 1)
	if bad == good {
		t.Fatal("fixture did not corrupt the episode")
	}
	post := func(body string) sleepPackageResult {
		req := httptest.NewRequest(http.MethodPost, "/health", strings.NewReader(body))
		req.Header.Set(metriccontract.Header, "2")
		req.Header.Set(hdrSyncKind, "history")
		req = req.WithContext(ctxdb.WithDB(req.Context(), db, "test"))
		w := httptest.NewRecorder()
		h.health(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		var response struct {
			SleepPackage sleepPackageResult `json:"sleep_package"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if err := h.waitForIngestJobs(ctx); err != nil {
			t.Fatal(err)
		}
		return response.SleepPackage
	}
	for attempt := 0; attempt < 2; attempt++ { // a resend after a lost ACK
		result := post(bad)
		if result.Status != "rejected" || strings.Join(result.RejectedDates, ",") != strings.Join(wakes, ",") || result.Reason == "" {
			t.Fatalf("attempt %d: response = %+v", attempt, result)
		}
	}
	rows, err := pool.Query(ctx, `SELECT processing_status,processing_error FROM health_records ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var status, message string
		if err := rows.Scan(&status, &message); err != nil {
			t.Fatal(err)
		}
		if status != "complete" || !strings.HasPrefix(message, sleepPackageRejectedPrefix+" dates="+strings.Join(wakes, ",")+": ") {
			t.Fatalf("receipt %s %q", status, message)
		}
	}
	rows.Close()
	var periods int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM sleep_period_coverage`).Scan(&periods); err != nil || periods != 0 {
		t.Fatalf("rejected package wrote %d periods (%v)", periods, err)
	}
	if counters := pendingAndJournal(t, ctx, db); counters.SleepPackageRejected != 2 || counters.Pending != 0 {
		t.Fatalf("admin counters = %+v", counters)
	}

	// Writer validation: one period whose window is not the tenant noon window.
	period := `"wake_date":"2022-03-02","source_epoch":"e1","capture_completeness":"complete","sync_generation":"h1","covered_interval_start":"2022-03-01T12:00:00Z"`
	shifted := strings.Replace(good, period, strings.Replace(period, "T12:00:00Z", "T11:00:00Z", 1), 1)
	if shifted == good {
		t.Fatal("fixture did not shift the period")
	}
	result := post(shifted)
	if result.Status != "partial" || strings.Join(result.RejectedDates, ",") != wakes[1] {
		t.Fatalf("partial response = %+v", result)
	}
	var status, message string
	if err := pool.QueryRow(ctx, `SELECT processing_status,processing_error FROM health_records ORDER BY id DESC LIMIT 1`).Scan(&status, &message); err != nil {
		t.Fatal(err)
	}
	if status != "complete" || !strings.HasPrefix(message, sleepPackageRejectedPrefix+" dates="+wakes[1]+": ") {
		t.Fatalf("partial receipt %s %q", status, message)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM sleep_period_coverage`).Scan(&periods); err != nil || periods != 1 {
		t.Fatalf("valid period of a partial package not written: %d (%v)", periods, err)
	}
}

// A crash right after a period commit (before the balance is recomputed)
// keeps the durable balance obligation; the next replay pass recomputes it
// and the snapshot equals a clean result.
func TestCrashAfterPeriodCommitRecomputesBalanceOnReplay(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_crash")
	wakes := dateRange("2022-03-01", 16)
	body := minimalHistorySleepPackage(wakes, "h1", 7)
	id := insertReceipt(t, db, body, historyProcessingKind)
	crashed := newHistoryHandler(&historyCalls{})
	// processAcceptedRecord commits points and periods; the process "dies"
	// before finishSyncChunk drains the balance journal.
	if _, _, err := crashed.processAcceptedRecord(db, id, []byte(body), historyProcessingKind, false); err != nil {
		t.Fatal(err)
	}
	var snapshots int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM sleep_duration_balance_snapshot`).Scan(&snapshots); err != nil || snapshots != 0 {
		t.Fatalf("snapshots before restart = %d (%v)", snapshots, err)
	}
	if counters := pendingAndJournal(t, ctx, db); counters.SleepBalanceDirtyDates != len(wakes) {
		t.Fatalf("durable obligation = %+v", counters)
	}
	restarted := newHistoryHandler(&historyCalls{})
	restarted.replayPending(ctx, db)
	if counters := pendingAndJournal(t, ctx, db); counters.SleepBalanceDirtyDates != 0 {
		t.Fatalf("obligation not drained = %+v", counters)
	}
	// The crashed run never refreshed caches; the clean comparison covers
	// the sleep tables only.
	got := sleepTablesOnly(sleepState(t, ctx, pool))
	want := sleepTablesOnly(cleanRebuild(t, []string{body}))
	if got != want {
		t.Fatalf("balance after replay differs from clean result:\n got:\n%s\nwant:\n%s", got, want)
	}
}

func sleepTablesOnly(state string) string {
	parts := strings.Split(state, "--\n")
	return strings.Join(parts[:4], "--\n")
}

// A period change recomputes only the affected output windows [D, D+13].
func TestBalanceRecomputesOnlyAffectedWindows(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_windows")
	h := newHistoryHandler(&historyCalls{})
	wakes := dateRange("2022-03-01", 40)
	body := minimalHistorySleepPackage(wakes, "h1", 7)
	id := insertReceipt(t, db, body, historyProcessingKind)
	h.processRecordJob(db, id, []byte(body), historyProcessingKind, syncPart{}, false)()

	// Correct one early night; the drain must recompute exactly 14 dates.
	correction := minimalHistorySleepPackage([]string{wakes[5]}, "h2", 5)
	cid := insertReceipt(t, db, correction, historyProcessingKind)
	if _, _, err := h.processAcceptedRecord(db, cid, []byte(correction), historyProcessingKind, false); err != nil {
		t.Fatal(err)
	}
	n, err := db.ReconcileDirtySleepBalances(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if n != 14 {
		t.Fatalf("recomputed %d dates, want 14", n)
	}
	got := sleepTablesOnly(sleepState(t, ctx, pool))
	want := sleepTablesOnly(cleanRebuild(t, []string{body, correction}))
	if got != want {
		t.Fatalf("windowed balance differs from clean rebuild:\n got:\n%s\nwant:\n%s", got, want)
	}
}

// The history scenario: a chunked session with a lost ACK (chunk resent),
// a pause longer than the session timeout, a regular sync in the middle, a
// full tenant lane (records refused and left pending) and a restart. After
// the replay, every receipt is complete, the journals are empty and the
// state equals a clean rebuild of the same packages.
func TestHistoryUploadScenarioEqualsCleanRebuild(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_scenario")
	const chunks = 6
	var packages []string
	for i := 0; i < chunks; i++ {
		packages = append(packages, minimalHistorySleepPackage(dateRange(addDays("2022-03-01", 5*i), 5), "h1", 6.5+0.1*float64(i)))
	}
	regular := `{"data":{"metrics":[{"name":"step_count","units":"count","grain":"hour_sum","data":[{"date":"2026-12-08 10:00:00 +0000","source":"Watch","qty":500}]}]}}`
	calls := &historyCalls{}
	var inlineMu sync.Mutex
	var inlineHistory []string
	inline := func(db *storage.DB, dates []string, scores bool) error {
		inlineMu.Lock()
		for _, date := range dates {
			if date < "2026-01-01" {
				inlineHistory = append(inlineHistory, date)
			}
		}
		inlineMu.Unlock()
		return db.UpsertRecentCache(dates, scores)
	}
	h := newHistoryHandler(calls)
	h.refreshCache = inline
	h.sessionWait = 150 * time.Millisecond
	part := func(chunk int) syncPart {
		return syncPart{ID: "session-1", Total: chunks, Chunk: chunk, HasChunk: true}
	}
	run := func(h *Handler, chunk int) {
		id := insertReceipt(t, db, packages[chunk], historyProcessingKind)
		if !h.enqueueRecord(db, id, nil, h.processRecordJob(db, id, []byte(packages[chunk]), historyProcessingKind, part(chunk), false)) {
			t.Fatalf("chunk %d refused", chunk)
		}
		if err := h.waitForIngestJobs(ctx); err != nil {
			t.Fatal(err)
		}
	}
	run(h, 0)
	run(h, 1)
	run(h, 1) // lost ACK: the client resends chunk 1
	h.sessMu.Lock()
	open := h.sessions[syncSessionKey{db: db, id: "session-1"}]
	if open == nil || open.received() != 2 {
		h.sessMu.Unlock()
		t.Fatal("a resent chunk must not advance the session")
	}
	h.sessMu.Unlock()
	// Regular sync in the middle: refreshed and notified at once, as regular.
	rid := insertReceipt(t, db, regular, "all")
	h.processRecordJob(db, rid, []byte(regular), "all", syncPart{}, false)()
	// Pause longer than the session timeout: the session flushes what it has.
	time.Sleep(400 * time.Millisecond)
	if err := h.waitForIngestJobs(ctx); err != nil {
		t.Fatal(err)
	}
	run(h, 2)
	// Full lane: chunk 3 is refused and stays pending for the replay.
	release := make(chan struct{})
	h.enqueueLane(db, func() { <-release }, false)
	for i := 0; i < jobQueueSize; i++ {
		h.enqueueLane(db, func() {}, false)
	}
	id3 := insertReceipt(t, db, packages[3], historyProcessingKind)
	if h.enqueueRecord(db, id3, nil, h.processRecordJob(db, id3, []byte(packages[3]), historyProcessingKind, part(3), false)) {
		t.Fatal("a full lane accepted the chunk")
	}
	close(release)
	if err := h.waitForIngestJobs(ctx); err != nil {
		t.Fatal(err)
	}
	// Restart: chunk 4 was accepted (raw durable) but the process died
	// before its job ran; chunk 5 arrives at the new process.
	id4 := insertReceipt(t, db, packages[4], historyProcessingKind)
	_ = id4
	restarted := newHistoryHandler(calls)
	restarted.refreshCache = inline
	restarted.sessionWait = 150 * time.Millisecond
	run(restarted, 5)
	if _, err := pool.Exec(ctx, `UPDATE health_records SET received_at=NOW()-interval '1 hour' WHERE processing_status='pending'`); err != nil {
		t.Fatal(err)
	}
	if n := restarted.replayPending(ctx, db); n != 2 {
		t.Fatalf("replay queued %d records, want 2 (refused and lost)", n)
	}
	if err := restarted.waitForIngestJobs(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond) // let the restarted session time out
	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := restarted.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
	if err := h.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}

	var notComplete int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM health_records WHERE processing_status<>'complete' OR processing_error IS NOT NULL`).Scan(&notComplete); err != nil || notComplete != 0 {
		t.Fatalf("receipts not clean: %d (%v)", notComplete, err)
	}
	if counters := pendingAndJournal(t, ctx, db); counters.SleepBalanceDirtyDates != 0 || counters.Pending != 0 {
		t.Fatalf("journal not drained: %+v", counters)
	}
	calls.mu.Lock()
	regularCalls := len(calls.regular)
	for _, dates := range calls.regular {
		if strings.Join(dates, ",") != "2026-12-08" {
			t.Errorf("history dates reached the regular (notifying) path: %v", dates)
		}
	}
	calls.mu.Unlock()
	if regularCalls != 1 {
		t.Fatalf("regular sync notifications = %d, want 1", regularCalls)
	}
	// History dates (sessions, the unbatched replay) never took the inline
	// aggregate and readiness-suffix refresh; they wait in the durable cache
	// journal for the coordinator, emulated here, under its repair limit.
	inlineMu.Lock()
	if len(inlineHistory) != 0 {
		t.Errorf("history dates refreshed inline: %v", inlineHistory)
	}
	inlineMu.Unlock()
	drainCacheJournal(t, ctx, db)
	want := cleanRebuild(t, append(append([]string(nil), packages...), regular))
	if got := sleepState(t, ctx, pool); got != want {
		t.Fatalf("scenario differs from clean rebuild:\n got:\n%s\nwant:\n%s", got, want)
	}
}
