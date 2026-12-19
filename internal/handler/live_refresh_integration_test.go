package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/ctxdb"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// ackProbe asks for the refresh state at the moment the acknowledgement is
// written, which is the earliest a client can re-read Today.
type ackProbe struct {
	*httptest.ResponseRecorder
	db      *storage.DB
	updated bool
}

func (p *ackProbe) Write(b []byte) (int, error) {
	// published=false: the upload is not calculated yet.
	p.updated = p.db.LiveRefreshPending(time.Now(), false)
	return p.ResponseRecorder.Write(b)
}

func TestLiveUploadReportsUpdatingUntilProcessed(t *testing.T) {
	_, db, _ := historyFixture(t, "live_refresh")
	body := `{"data":{"metrics":[{"name":"step_count","units":"count","data":[{"date":"2026-12-19 10:00:00 +0000","source":"Watch","qty":100}]}]}}`
	post := func(h *Handler, kind string) *ackProbe {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/health", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if kind != "" {
			req.Header.Set(hdrSyncKind, kind)
		}
		p := &ackProbe{ResponseRecorder: httptest.NewRecorder(), db: db}
		h.health(p, req.WithContext(ctxdb.WithDB(req.Context(), db, "live_refresh")))
		if p.Code != http.StatusOK {
			t.Fatalf("status %d: %s", p.Code, p.Body.String())
		}
		return p
	}

	history := newHistoryHandler(&historyCalls{})
	if post(history, syncKindHistory).updated {
		t.Fatal("a history upload reported Today as updating")
	}
	history.jobsWG.Wait()

	entered, finish := make(chan struct{}), make(chan struct{})
	live := New(nil, func(*storage.DB, []string, bool) { close(entered); <-finish }, health.HRZones{})
	if !post(live, "").updated {
		t.Fatal("not updating when the upload is acknowledged")
	}
	<-entered
	if !db.LiveRefreshPending(time.Now(), true) {
		t.Fatal("not updating while the receipt is processed")
	}
	close(finish)
	live.jobsWG.Wait()
	if db.LiveRefreshPending(time.Now(), true) {
		t.Fatal("still updating after processing")
	}
}
