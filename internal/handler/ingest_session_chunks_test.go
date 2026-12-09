package handler

import (
	"context"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"
	"time"

	"health-receiver/internal/storage"
)

type flushRecorder struct {
	mu      sync.Mutex
	regular [][]string
	history [][]string
	done    chan struct{}
}

func newChunkHandler(rec *flushRecorder, wait time.Duration) *Handler {
	rec.done = make(chan struct{}, 16)
	record := func(target *[][]string) func(*storage.DB, []string, bool) {
		return func(_ *storage.DB, dates []string, _ bool) {
			copyDates := append([]string(nil), dates...)
			sort.Strings(copyDates)
			rec.mu.Lock()
			*target = append(*target, copyDates)
			rec.mu.Unlock()
			rec.done <- struct{}{}
		}
	}
	return &Handler{
		lanes:         make(map[*storage.DB]*ingestLane),
		sessions:      make(map[syncSessionKey]*syncSession),
		sessionWait:   wait,
		refreshCache:  func(*storage.DB, []string, bool) error { return nil },
		onNewData:     record(&rec.regular),
		onHistoryData: record(&rec.history),
	}
}

func (rec *flushRecorder) counts() (int, int) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return len(rec.regular), len(rec.history)
}

func waitFlush(t *testing.T, rec *flushRecorder) {
	t.Helper()
	select {
	case <-rec.done:
	case <-time.After(5 * time.Second):
		t.Fatal("session did not flush")
	}
}

func historyPart(chunk int) syncPart {
	return syncPart{ID: "s", Total: 3, Chunk: chunk, HasChunk: true, History: true}
}

// A chunk resent after a lost ACK carries the same number and must not close
// the session early; the session completes when every distinct chunk landed.
func TestSyncSessionCountsDistinctChunks(t *testing.T) {
	rec := &flushRecorder{}
	h := newChunkHandler(rec, time.Hour)
	db := &storage.DB{}
	h.finalizeChunk(historyPart(0), db, []string{"2022-03-01"}, false)
	h.finalizeChunk(historyPart(1), db, []string{"2022-03-02"}, false)
	h.finalizeChunk(historyPart(1), db, []string{"2022-03-02"}, false) // resend
	if r, hi := rec.counts(); r+hi != 0 {
		t.Fatal("a resent chunk closed the session early")
	}
	h.finalizeChunk(historyPart(2), db, []string{"2022-03-03"}, false)
	waitFlush(t, rec)
	if r, hi := rec.counts(); r != 0 || hi != 1 || len(rec.history[0]) != 3 {
		t.Fatalf("regular=%v history=%v", rec.regular, rec.history)
	}
	// A late resend of the last chunk after completion closes at once
	// (the remembered chunk set is complete) instead of waiting a timeout.
	h.finalizeChunk(historyPart(2), db, []string{"2022-03-03"}, false)
	waitFlush(t, rec)
	if _, hi := rec.counts(); hi != 2 {
		t.Fatalf("resent final chunk did not flush at once: %v", rec.history)
	}
}

// Clients without X-Sync-Chunk keep the established per-POST counting.
func TestSyncSessionWithoutChunkNumbersCountsPosts(t *testing.T) {
	rec := &flushRecorder{}
	h := newChunkHandler(rec, time.Hour)
	db := &storage.DB{}
	part := syncPart{ID: "legacy", Total: 2}
	h.finalizeChunk(part, db, []string{"2026-12-01"}, false)
	h.finalizeChunk(part, db, []string{"2026-12-01"}, false)
	waitFlush(t, rec)
	if r, hi := rec.counts(); r != 1 || hi != 0 {
		t.Fatalf("regular=%v history=%v", rec.regular, rec.history)
	}
}

// A pause longer than the session timeout flushes what arrived; the resumed
// session keeps counting from the remembered chunks and completes on the
// last missing chunk without another timeout.
func TestSyncSessionResumesAfterTimeout(t *testing.T) {
	rec := &flushRecorder{}
	h := newChunkHandler(rec, 50*time.Millisecond)
	db := &storage.DB{}
	h.finalizeChunk(historyPart(0), db, []string{"2022-03-01"}, false)
	waitFlush(t, rec) // timeout flush of chunk 0
	h.sessionWait = time.Hour
	h.finalizeChunk(historyPart(1), db, []string{"2022-03-02"}, false)
	if _, hi := rec.counts(); hi != 1 {
		t.Fatal("resumed session flushed before its last chunk")
	}
	h.finalizeChunk(historyPart(2), db, []string{"2022-03-03"}, false)
	waitFlush(t, rec)
	if _, hi := rec.counts(); hi != 2 || len(rec.history[1]) != 2 {
		t.Fatalf("history flushes = %v", rec.history)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := h.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

// A session is history only while every chunk carries the marker; an
// unbatched regular sync in the middle is refreshed and notified at once on
// the regular (notifying) path.
func TestSyncSessionHistoryRouting(t *testing.T) {
	rec := &flushRecorder{}
	h := newChunkHandler(rec, time.Hour)
	db := &storage.DB{}
	h.finalizeChunk(historyPart(0), db, []string{"2022-03-01"}, false)
	h.finalizeChunk(syncPart{}, db, []string{"2026-12-09"}, true) // regular sync midway
	waitFlush(t, rec)
	if r, hi := rec.counts(); r != 1 || hi != 0 || rec.regular[0][0] != "2026-12-09" {
		t.Fatalf("midway sync: regular=%v history=%v", rec.regular, rec.history)
	}
	mixed := syncPart{ID: "s", Total: 3, Chunk: 1, HasChunk: true} // no marker
	h.finalizeChunk(mixed, db, []string{"2022-03-02"}, false)
	h.finalizeChunk(historyPart(2), db, []string{"2022-03-03"}, false)
	waitFlush(t, rec)
	if r, hi := rec.counts(); r != 2 || hi != 0 {
		t.Fatalf("a session with an unmarked chunk must notify as regular: regular=%v history=%v", rec.regular, rec.history)
	}
}

func TestSyncPartFromRequest(t *testing.T) {
	for _, c := range []struct {
		chunk    string
		want     int
		hasChunk bool
	}{{"", 0, false}, {"3", 3, true}, {"0", 0, true}, {"-1", 0, false}, {"x", 0, false}} {
		req := httptest.NewRequest("POST", "/health", nil)
		req.Header.Set(hdrSyncSession, "s")
		req.Header.Set(hdrSyncSessionTotal, "4")
		if c.chunk != "" {
			req.Header.Set(hdrSyncChunk, c.chunk)
		}
		part := syncPartFromRequest(req)
		if part.ID != "s" || part.Total != 4 || part.Chunk != c.want || part.HasChunk != c.hasChunk {
			t.Fatalf("%q: %+v", c.chunk, part)
		}
	}
	req := httptest.NewRequest("POST", "/health", nil)
	for value, want := range map[string]bool{"": false, "history": true, " History ": true, "regular": false} {
		req.Header.Set(hdrSyncKind, value)
		if got := isHistorySyncRequest(req); got != want {
			t.Fatalf("X-Sync-Kind %q = %v", value, got)
		}
	}
}

func TestFilterPointsByKindKeepsHistoryReceiptsWhole(t *testing.T) {
	points := []storage.MetricPoint{{MetricName: "step_count"}, {MetricName: "heart_rate"}}
	if got := filterPointsByKind(points, historyProcessingKind); len(got) != 2 {
		t.Fatalf("history receipt filtered: %v", got)
	}
}
