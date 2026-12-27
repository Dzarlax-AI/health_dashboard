package handler

import (
	"encoding/json"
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

// Codex review of A3, round 2.

// Blocker 1: a retry that arrives after more receipts than the lookup scans
// gets a new, newer receipt. The writers' precedence rule (a history receipt
// never replaces a period, its episodes or a night written by an ordinary
// receipt) keeps the live correction anyway.
func TestHistoryRetryBeyondLookupWindowKeepsLiveCorrection(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_retry_window")
	h := newHistoryHandler(&historyCalls{})
	wake := "2022-03-01"
	original := minimalHistorySleepPackage([]string{wake}, "h1", 7)
	first := postHealth(t, h, db, original, historyHeaders("job-1", 3, 0))
	postHealth(t, h, db, minimalHistorySleepPackage([]string{wake}, "live", 5), nil)
	h.drainSleepBalances(db)
	corrected := sleepState(t, ctx, pool)

	// Push the original out of the lookup window (more than 100 000 newer
	// receipt ids) without writing 100 000 rows.
	if _, err := pool.Exec(ctx, `SELECT setval(pg_get_serial_sequence('health_records','id'), (SELECT MAX(id) FROM health_records) + 200000)`); err != nil {
		t.Fatal(err)
	}
	insertReceipt(t, db, `{"data":{"metrics":[]}}`, "all")
	if _, err := pool.Exec(ctx, `UPDATE health_records SET processing_status='complete' WHERE payload='{"data":{"metrics":[]}}'`); err != nil {
		t.Fatal(err)
	}

	retry := postHealth(t, h, db, original, historyHeaders("job-1", 3, 0))
	if retry.ID == first.ID {
		t.Fatal("fixture: the original receipt must be outside the lookup window")
	}
	h.drainSleepBalances(db)
	if got := sleepState(t, ctx, pool); got != corrected {
		t.Fatalf("a delayed history retry replaced the live correction:\n got:\n%s\nwant:\n%s", got, corrected)
	}
	// A different history version of the live night (a later upload job)
	// does not replace it either: precedence is by rule, not receipt order.
	postHealth(t, h, db, minimalHistorySleepPackage([]string{wake}, "h3", 8), historyHeaders("job-4", 1, 0))
	h.drainSleepBalances(db)
	if got := sleepState(t, ctx, pool); got != corrected {
		t.Fatalf("a newer history version replaced the live night:\n got:\n%s\nwant:\n%s", got, corrected)
	}
	// History still fills absent nights and replaces its own versions.
	postHealth(t, h, db, minimalHistorySleepPackage([]string{"2022-03-02"}, "h1", 7), historyHeaders("job-2", 2, 0))
	postHealth(t, h, db, minimalHistorySleepPackage([]string{"2022-03-02"}, "h2", 6), historyHeaders("job-3", 1, 0))
	var generation string
	if err := pool.QueryRow(ctx, `SELECT coverage_generation FROM sleep_period_coverage WHERE wake_date='2022-03-02'`).Scan(&generation); err != nil || generation != "h2" {
		t.Fatalf("history did not replace its own period: %q (%v)", generation, err)
	}
}

// Blocker 2: overlapping identical history POSTs return one receipt.
func TestConcurrentIdenticalHistoryPostsShareOneReceipt(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_concurrent")
	h := newHistoryHandler(&historyCalls{})
	for round := 0; round < 5; round++ {
		body := minimalHistorySleepPackage([]string{addDays("2022-03-01", round)}, "h1", 7)
		const posts = 8
		start := make(chan struct{})
		ids := make(chan int64, posts)
		errs := make(chan string, posts)
		var wg sync.WaitGroup
		for i := 0; i < posts; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodPost, "/health", strings.NewReader(body))
				req.Header.Set(metriccontract.Header, "2")
				for k, v := range historyHeaders("job-c", 5, round) {
					req.Header.Set(k, v)
				}
				req = req.WithContext(ctxdb.WithDB(req.Context(), db, "test"))
				<-start
				w := httptest.NewRecorder()
				h.health(w, req)
				var response ingestResponse
				if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil {
					errs <- w.Body.String()
					return
				}
				ids <- response.ID
			}()
		}
		close(start)
		wg.Wait()
		close(ids)
		close(errs)
		for msg := range errs {
			t.Fatalf("round %d: POST failed: %s", round, msg)
		}
		seen := map[int64]bool{}
		for id := range ids {
			seen[id] = true
		}
		if len(seen) != 1 {
			t.Fatalf("round %d: identical concurrent POSTs got receipts %v", round, seen)
		}
	}
	if err := h.waitForIngestJobs(ctx); err != nil {
		t.Fatal(err)
	}
	var receipts int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM health_records`).Scan(&receipts); err != nil || receipts != 5 {
		t.Fatalf("receipts = %d (%v), want 5", receipts, err)
	}
}

// Blocker 3: a writer (the grid pass) that read the old period and saves after a
// correction committed and drained must not leave a stale snapshot behind
// the cleared obligation.
func TestDisplaySnapshotRacingCorrectionIsNotLeftStale(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_display_race")
	h := newHistoryHandler(&historyCalls{})
	body := minimalHistorySleepPackage(dateRange("2022-03-01", 3), "h1", 7)
	id := insertReceipt(t, db, body, historyProcessingKind)
	h.processRecordJob(db, id, []byte(body), historyProcessingKind, syncPart{}, false)()

	const date = "2022-03-06" // after the latest coverage, not yet saved
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var calls int
	var mu sync.Mutex
	restore := storage.SetSleepBalanceBeforeSaveHookForTest(func(wake string) {
		if wake != date {
			return
		}
		mu.Lock()
		calls++
		mu.Unlock()
		once.Do(func() {
			close(entered)
			<-release
		})
	})
	t.Cleanup(restore)
	done := make(chan error, 1)
	go func() {
		_, err := db.ReconcileSleepDurationBalance(ctx, date, time.Now())
		done <- err
	}()
	<-entered
	correction := minimalHistorySleepPackage([]string{"2022-03-02"}, "h2", 4)
	cid := insertReceipt(t, db, correction, historyProcessingKind)
	if _, _, err := h.processAcceptedRecord(db, cid, []byte(correction), historyProcessingKind, false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReconcileDirtySleepBalances(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	restore()
	if n, err := db.ReconcileDirtySleepBalances(ctx, time.Now()); err != nil || n != 0 {
		t.Fatalf("journal after the race: %d (%v)", n, err)
	}
	hash := func() string {
		t.Helper()
		var value string
		if err := pool.QueryRow(ctx, `SELECT input_hash FROM sleep_duration_balance_snapshot WHERE wake_date=$1`, date).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	saved := hash()
	if _, err := db.ReconcileSleepDurationBalance(ctx, date, time.Now()); err != nil {
		t.Fatal(err)
	}
	if fresh := hash(); fresh != saved {
		t.Fatalf("stale snapshot saved after the drain: saved %s, fresh %s", saved, fresh)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls < 2 {
		t.Fatalf("the racing snapshot was saved without recomputation (%d computations)", calls)
	}
}

// A night the phone never confirmed stays partial. The complete night of a later
// history upload finishes it, and a second one replaces nothing.
func TestHistoryFinishesAPartialNight(t *testing.T) {
	ctx, db, pool := historyFixture(t, "history_partial")
	h := newHistoryHandler(&historyCalls{})
	wake := "2022-03-01"
	night := func() (capture string, hours float64) {
		t.Helper()
		h.drainSleepBalances(db)
		if err := pool.QueryRow(ctx, `SELECT capture_completeness, duration_hours FROM completed_night_sleep WHERE wake_date=$1`, wake).Scan(&capture, &hours); err != nil {
			t.Fatal(err)
		}
		return capture, hours
	}
	// The coverage of the night is the first one in the package.
	partial := strings.Replace(minimalHistorySleepPackage([]string{wake}, "live", 5), `"capture_completeness":"complete"`, `"capture_completeness":"partial"`, 1)
	postHealth(t, h, db, partial, nil)
	if capture, hours := night(); capture != "partial" || hours != 5 {
		t.Fatalf("fixture: %s %g", capture, hours)
	}
	postHealth(t, h, db, minimalHistorySleepPackage([]string{wake}, "h1", 7), historyHeaders("job-1", 1, 0))
	if capture, hours := night(); capture != "complete" || hours != 7 {
		t.Fatalf("history left the night %s %g", capture, hours)
	}
	postHealth(t, h, db, partial, nil)
	if capture, hours := night(); capture != "complete" || hours != 7 {
		t.Fatalf("a partial night replaced the complete one: %s %g", capture, hours)
	}
}
