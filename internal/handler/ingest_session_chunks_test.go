package handler

import (
	"context"
	"net/http/httptest"
	"sort"
	"strings"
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

// Routing is per date: an unbatched regular sync in the middle is refreshed
// and notified at once on the regular (notifying) path; inside a mixed
// session only the dates an unmarked chunk contributed go to the regular
// path, and the history chunks' dates stay on the history path.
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
	waitFlush(t, rec)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.regular) != 2 || strings.Join(rec.regular[1], ",") != "2022-03-02" ||
		len(rec.history) != 1 || strings.Join(rec.history[0], ",") != "2022-03-01,2022-03-03" {
		t.Fatalf("mixed session: regular=%v history=%v", rec.regular, rec.history)
	}
}

// Codex A3 round 1 (warning 5): an unmarked chunk that contributed no dates
// (for example an empty regular sync carrying the session headers) must not
// move the history chunks' dates onto the notifying path.
func TestSyncSessionEmptyUnmarkedChunkKeepsHistoryRouting(t *testing.T) {
	rec := &flushRecorder{}
	h := newChunkHandler(rec, time.Hour)
	db := &storage.DB{}
	h.finalizeChunk(syncPart{ID: "s", Total: 3, Chunk: 0, HasChunk: true}, db, nil, true) // unmarked, no dates
	h.finalizeChunk(historyPart(1), db, []string{"2022-03-01"}, false)
	h.finalizeChunk(historyPart(2), db, []string{"2022-03-02"}, false)
	waitFlush(t, rec)
	if r, hi := rec.counts(); r != 0 || hi != 1 {
		t.Fatalf("regular=%v history=%v", rec.regular, rec.history)
	}
}

// History dates never take the inline aggregate refresh: they reach the
// coordinator not-ready, so its historical repair limit bounds the work.
func TestHistoryDatesSkipInlineRefresh(t *testing.T) {
	rec := &flushRecorder{}
	h := newChunkHandler(rec, time.Hour)
	var refreshes int
	h.refreshCache = func(*storage.DB, []string, bool) error { refreshes++; return nil }
	var readyFlags []bool
	h.onHistoryData = func(_ *storage.DB, _ []string, ready bool) {
		readyFlags = append(readyFlags, ready)
		rec.done <- struct{}{}
	}
	db := &storage.DB{}
	h.finalizeChunk(syncPart{History: true}, db, []string{"2022-03-01"}, true) // unbatched (replay)
	h.finalizeChunk(historyPart(0), db, []string{"2022-03-02"}, true)
	h.finalizeChunk(historyPart(1), db, []string{"2022-03-03"}, true)
	h.finalizeChunk(historyPart(2), db, []string{"2022-03-04"}, true)
	waitFlush(t, rec)
	waitFlush(t, rec)
	if refreshes != 0 || len(readyFlags) != 2 || readyFlags[0] || readyFlags[1] {
		t.Fatalf("refreshes=%d ready=%v", refreshes, readyFlags)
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

// X-Sync-Session-Total is a recount (posted plus queued chunks): the latest
// positive value wins, so a total that shrinks when empty chunks are skipped
// closes the session on the last real chunk. A constant total and a chunk
// without the header keep the established behaviour.
func TestSyncSessionUsesLatestPositiveTotal(t *testing.T) {
	part := func(id string, chunk, total int) syncPart {
		return syncPart{ID: id, Total: total, Chunk: chunk, HasChunk: true, History: true}
	}
	notFlushed := func(t *testing.T, rec *flushRecorder) {
		t.Helper()
		if r, hi := rec.counts(); r+hi != 0 {
			t.Fatalf("session closed early: regular=%v history=%v", rec.regular, rec.history)
		}
	}
	db := &storage.DB{}

	t.Run("shrinking", func(t *testing.T) {
		rec := &flushRecorder{}
		h := newChunkHandler(rec, time.Hour)
		h.finalizeChunk(part("shrink", 0, 5), db, []string{"2022-03-01"}, false)
		h.finalizeChunk(part("shrink", 1, 4), db, []string{"2022-03-02"}, false)
		notFlushed(t, rec)
		// Two queued chunks turned out empty: chunk 2 is the last real one.
		h.finalizeChunk(part("shrink", 2, 3), db, []string{"2022-03-03"}, false)
		waitFlush(t, rec)
		if _, hi := rec.counts(); hi != 1 || len(rec.history[0]) != 3 {
			t.Fatalf("history=%v", rec.history)
		}
	})

	t.Run("constant", func(t *testing.T) {
		rec := &flushRecorder{}
		h := newChunkHandler(rec, time.Hour)
		h.finalizeChunk(part("const", 0, 3), db, []string{"2022-03-01"}, false)
		h.finalizeChunk(part("const", 1, 3), db, []string{"2022-03-02"}, false)
		notFlushed(t, rec)
		h.finalizeChunk(part("const", 2, 3), db, []string{"2022-03-03"}, false)
		waitFlush(t, rec)
		if _, hi := rec.counts(); hi != 1 {
			t.Fatalf("history=%v", rec.history)
		}
	})

	t.Run("missing", func(t *testing.T) {
		rec := &flushRecorder{}
		h := newChunkHandler(rec, time.Hour)
		h.finalizeChunk(part("missing", 0, 3), db, []string{"2022-03-01"}, false)
		h.finalizeChunk(part("missing", 1, 0), db, []string{"2022-03-02"}, false) // header absent
		notFlushed(t, rec)
		h.finalizeChunk(part("missing", 2, 0), db, []string{"2022-03-03"}, false)
		waitFlush(t, rec)
		if _, hi := rec.counts(); hi != 1 {
			t.Fatalf("history=%v", rec.history)
		}

		// A session that never receives a total closes only on its timeout.
		rec2 := &flushRecorder{}
		h2 := newChunkHandler(rec2, 50*time.Millisecond)
		h2.finalizeChunk(part("none", 0, 0), db, []string{"2022-03-01"}, false)
		notFlushed(t, rec2)
		waitFlush(t, rec2)
	})
}

// Codex round 2, finding 4: the app replays a chunk's exact bytes, old total
// included. A total from an already-counted chunk number is ignored, and the
// accepted total survives a session that is reopened after its timeout.
func TestSyncSessionIgnoresTotalFromReplayedChunk(t *testing.T) {
	part := func(id string, chunk, total int) syncPart {
		return syncPart{ID: id, Total: total, Chunk: chunk, HasChunk: true, History: true}
	}
	db := &storage.DB{}

	t.Run("open", func(t *testing.T) {
		rec := &flushRecorder{}
		h := newChunkHandler(rec, time.Hour)
		h.finalizeChunk(part("replay", 0, 2), db, []string{"2022-03-01"}, false)
		h.finalizeChunk(part("replay", 1, 3), db, []string{"2022-03-02"}, false)
		h.finalizeChunk(part("replay", 0, 2), db, []string{"2022-03-01"}, false) // replayed bytes
		if r, hi := rec.counts(); r+hi != 0 {
			t.Fatalf("replayed chunk closed the session with chunk 2 outstanding: %v", rec.history)
		}
		h.finalizeChunk(part("replay", 2, 3), db, []string{"2022-03-03"}, false)
		waitFlush(t, rec)
		if _, hi := rec.counts(); hi != 1 || len(rec.history[0]) != 3 {
			t.Fatalf("history=%v", rec.history)
		}
	})

	t.Run("reopened", func(t *testing.T) {
		rec := &flushRecorder{}
		h := newChunkHandler(rec, 50*time.Millisecond)
		h.finalizeChunk(part("reopen", 0, 2), db, []string{"2022-03-01"}, false)
		h.finalizeChunk(part("reopen", 1, 3), db, []string{"2022-03-02"}, false)
		waitFlush(t, rec) // timeout flush; chunks {0,1} and total 3 remembered
		h.finalizeChunk(part("reopen", 0, 2), db, []string{"2022-03-01"}, false)
		select {
		case <-rec.done:
			t.Fatal("replayed chunk closed the reopened session with chunk 2 outstanding")
		case <-time.After(20 * time.Millisecond):
		}
		h.finalizeChunk(part("reopen", 2, 3), db, []string{"2022-03-03"}, false)
		waitFlush(t, rec)
	})
}
