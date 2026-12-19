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
	"testing"
	"time"

	"health-receiver/internal/ctxdb"
	"health-receiver/internal/metriccontract"
	"health-receiver/internal/storage"
)

// Codex review of A3, round 1.

type ingestResponse struct {
	ID           int64              `json:"id"`
	SyncKind     string             `json:"sync_kind"`
	SleepPackage sleepPackageResult `json:"sleep_package"`
}

func postHealth(t *testing.T, h *Handler, db *storage.DB, body string, headers map[string]string) ingestResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/health", strings.NewReader(body))
	req.Header.Set(metriccontract.Header, "2")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req = req.WithContext(ctxdb.WithDB(req.Context(), db, "test"))
	w := httptest.NewRecorder()
	h.health(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var response ingestResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if err := h.waitForIngestJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	return response
}

func historyHeaders(session string, total, chunk int) map[string]string {
	return map[string]string{
		hdrSyncKind:         syncKindHistory,
		hdrSyncSession:      session,
		hdrSyncSessionTotal: fmt.Sprint(total),
		hdrSyncChunk:        fmt.Sprint(chunk),
	}
}

// Critical 1: history chunk -> live correction -> identical history retry
// (lost ACK). The retry keeps the original receipt, so the newer live
// correction of the night (period, episodes and night_sleep_total) survives.
func TestHistoryRetryAfterLiveCorrectionKeepsCorrection(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_retry")
	h := newHistoryHandler(&historyCalls{})
	wake := "2022-03-01"
	original := minimalHistorySleepPackage([]string{wake}, "h1", 7)
	first := postHealth(t, h, db, original, historyHeaders("job-1", 3, 0))

	live := minimalHistorySleepPackage([]string{wake}, "live", 5)
	postHealth(t, h, db, live, nil)
	h.drainSleepBalances(db)
	corrected := sleepState(t, ctx, pool)
	if !strings.Contains(corrected, "night_sleep_total|2022-03-01 05:00:00 +0000|Watch|5\n") {
		t.Fatalf("fixture: live correction not stored:\n%s", corrected)
	}

	retry := postHealth(t, h, db, original, historyHeaders("job-1", 3, 0))
	if retry.ID != first.ID || retry.SyncKind != syncKindHistory {
		t.Fatalf("retry receipt %d (sync_kind %q), want the original %d", retry.ID, retry.SyncKind, first.ID)
	}
	h.drainSleepBalances(db)
	if got := sleepState(t, ctx, pool); got != corrected {
		t.Fatalf("identical history retry replaced the newer correction:\n got:\n%s\nwant:\n%s", got, corrected)
	}
	var receipts int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM health_records`).Scan(&receipts); err != nil || receipts != 2 {
		t.Fatalf("receipts = %d (%v), want 2", receipts, err)
	}
	if status, message := receiptStatus(t, ctx, pool, first.ID); status != "complete" || message != "" {
		t.Fatalf("original receipt %s %q", status, message)
	}

	// A 413 split reuses the chunk number with another body: a new receipt.
	piece := minimalHistorySleepPackage([]string{"2022-03-02"}, "h1", 7)
	split := postHealth(t, h, db, piece, historyHeaders("job-1", 3, 0))
	if split.ID == first.ID {
		t.Fatal("a split piece with another body reused the original receipt")
	}
	// The same body in another session or chunk is another chunk too.
	other := postHealth(t, h, db, original, historyHeaders("job-1", 3, 1))
	if other.ID == first.ID {
		t.Fatal("the same body under another chunk number reused the receipt")
	}
}

// localPeriodUpload is one complete period over the tenant-local noon window
// of loc, with one episode, inside an ordinary upload.
func localPeriodUpload(wake string, loc *time.Location) string {
	day, err := time.ParseInLocation("2006-01-02", wake, loc)
	if err != nil {
		panic(err)
	}
	start, end := day.Add(-12*time.Hour), day.Add(12*time.Hour)
	period := fmt.Sprintf(`{"wake_date":%q,"source_epoch":"e1","capture_completeness":"complete","sync_generation":"g1","covered_interval_start":%q,"covered_interval_end":%q}`,
		wake, start.Format(time.RFC3339), end.Format(time.RFC3339))
	episode := fmt.Sprintf(`{"wake_date":%q,"source":"Watch","source_epoch":"e1","sync_generation":"g1","start":%q,"end":%q}`,
		wake, day.Add(-1*time.Hour).Format(time.RFC3339), day.Add(6*time.Hour).Format(time.RFC3339))
	return `{"data":{"metrics":[],"sleep_period_coverage":[` + period + `],"completed_sleep_episodes":[` + episode + `]}}`
}

// Critical 2: a transient timezone read failure never rejects a valid
// period. The response reports "pending", the receipt stays pending with the
// write-failure prefix, and the replay stores the period once the read works.
func TestTransientTimezoneFailureKeepsPeriodPending(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_tz")
	if err := db.SaveSettings(map[string]string{"timezone": "Europe/Belgrade"}); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	body := localPeriodUpload("2026-06-10", loc)
	h := newHistoryHandler(&historyCalls{})

	restore := storage.SetTimezoneLookupFailureForTest(errors.New("injected settings read failure"))
	t.Cleanup(restore)
	response := postHealth(t, h, db, body, nil)
	restore()
	if response.SleepPackage.Status != "pending" || len(response.SleepPackage.RejectedDates) != 0 {
		t.Fatalf("preview during the failure = %+v, want pending without rejection", response.SleepPackage)
	}
	status, message := receiptStatus(t, ctx, pool, response.ID)
	if status != "pending" || !strings.HasPrefix(message, sleepPeriodWriteFailedPrefix+" dates=2026-06-10") {
		t.Fatalf("receipt during the failure: %s %q", status, message)
	}
	var periods int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM sleep_period_coverage`).Scan(&periods); err != nil || periods != 0 {
		t.Fatalf("periods during the failure = %d (%v)", periods, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE health_records SET received_at=NOW()-interval '1 hour' WHERE id=$1`, response.ID); err != nil {
		t.Fatal(err)
	}
	if n := h.replayPending(ctx, db); n != 1 {
		t.Fatalf("replayed %d records", n)
	}
	if err := h.waitForIngestJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if status, message := receiptStatus(t, ctx, pool, response.ID); status != "complete" || message != "" {
		t.Fatalf("receipt after replay: %s %q", status, message)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM sleep_period_coverage WHERE wake_date='2026-06-10'`).Scan(&periods); err != nil || periods != 1 {
		t.Fatalf("periods after replay = %d (%v)", periods, err)
	}
	if again := previewSleepPackage(db, []byte(body)); again == nil || again.Status != "accepted" {
		t.Fatalf("preview after the failure = %+v", again)
	}
}

// Warning 3: the drain also recomputes snapshots already saved inside
// [D, D+13] after the latest covered period (the grid pass saved today's), and
// leaves snapshots outside every window alone.
func TestBalanceDrainRecomputesSavedSnapshotsAfterCoverage(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_saved")
	h := newHistoryHandler(&historyCalls{})
	wakes := dateRange("2022-03-01", 5)
	body := minimalHistorySleepPackage(wakes, "h1", 7)
	id := insertReceipt(t, db, body, historyProcessingKind)
	h.processRecordJob(db, id, []byte(body), historyProcessingKind, syncPart{}, false)()
	now := time.Now()
	for _, date := range []string{"2022-03-10", "2022-03-25"} {
		if _, err := db.ReconcileSleepDurationBalance(ctx, date, now); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := func(date string) string {
		t.Helper()
		var value string
		if err := pool.QueryRow(ctx, `SELECT input_hash||'|'||COALESCE(balance_hours::text,'null')||'|'||calculated_at::text FROM sleep_duration_balance_snapshot WHERE wake_date=$1`, date).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before10, before25 := snapshot("2022-03-10"), snapshot("2022-03-25")

	correction := minimalHistorySleepPackage([]string{"2022-03-03"}, "h2", 4)
	cid := insertReceipt(t, db, correction, historyProcessingKind)
	if _, _, err := h.processAcceptedRecord(db, cid, []byte(correction), historyProcessingKind, false); err != nil {
		t.Fatal(err)
	}
	n, err := db.ReconcileDirtySleepBalances(ctx, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	// Window 03-03..03-05 (latest coverage) plus the saved 03-10.
	if n != 4 {
		t.Fatalf("recomputed %d dates, want 4", n)
	}
	after10 := snapshot("2022-03-10")
	if after10 == before10 {
		t.Fatal("the saved snapshot inside the window stayed stale")
	}
	if _, err := db.ReconcileSleepDurationBalance(ctx, "2022-03-10", now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if fresh := snapshot("2022-03-10"); strings.Split(fresh, "|")[0] != strings.Split(after10, "|")[0] {
		t.Fatalf("drained snapshot %s differs from a fresh computation %s", after10, fresh)
	}
	if snapshot("2022-03-25") != before25 {
		t.Fatal("a snapshot outside every window was recomputed")
	}
}

// Warning 4: replaying several pending score-bearing history receipts never
// runs the inline aggregate refresh or the readiness suffix per receipt; the
// dates reach the (throttled) coordinator not-ready and stay in the durable
// cache journal until it rebuilds them.
func TestReplayOfPendingHistoryReceiptsSkipsInlineRefresh(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_replay_scores")
	var mu sync.Mutex
	var inline int
	var ready []bool
	h := newHistoryHandler(&historyCalls{})
	h.refreshCache = func(*storage.DB, []string, bool) error {
		mu.Lock()
		inline++
		mu.Unlock()
		return nil
	}
	h.SetHistoryRefresh(func(_ *storage.DB, _ []string, cacheReady bool) {
		mu.Lock()
		ready = append(ready, cacheReady)
		mu.Unlock()
	})
	var ids []int64
	for i := 0; i < 3; i++ {
		body := fmt.Sprintf(`{"data":{"metrics":[{"name":"heart_rate_variability","units":"ms","data":[{"date":"2021-0%d-10 05:00:00 +0000","source":"Watch","qty":50}]}]}}`, i+1)
		ids = append(ids, insertReceipt(t, db, body, historyProcessingKind))
	}
	if _, err := pool.Exec(ctx, `UPDATE health_records SET received_at=NOW()-interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	if n := h.replayPending(ctx, db); n != 3 {
		t.Fatalf("replayed %d records", n)
	}
	if err := h.waitForIngestJobs(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if status, _ := receiptStatus(t, ctx, pool, id); status != "complete" {
			t.Fatalf("receipt %d %s", id, status)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if inline != 0 || len(ready) != 3 || ready[0] || ready[1] || ready[2] {
		t.Fatalf("inline refreshes=%d coordinator ready flags=%v", inline, ready)
	}
	dirty, err := db.CaptureCacheDirty(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, date := range []string{"2021-01-10", "2021-02-10", "2021-03-10"} {
		if _, ok := dirty[date]; !ok {
			t.Fatalf("%s is not in the durable cache journal: %v", date, dirty)
		}
	}
}
