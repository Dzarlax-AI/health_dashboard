package handler

import (
	"sync"
	"testing"
	"time"

	"health-receiver/internal/storage"
)

func newLaneHandler() *Handler {
	return &Handler{
		lanes:   make(map[*storage.DB]*ingestLane),
		laneSem: make(chan struct{}, maxIngestConcurrency),
	}
}

// A job holding tenant A's lane (as a backfill holding cacheMu would) must not
// delay tenant B.
func TestIngestLaneBlockedTenantDoesNotDelayOtherTenant(t *testing.T) {
	h := newLaneHandler()
	a, b := &storage.DB{}, &storage.DB{}
	release := make(chan struct{})
	h.enqueue(a, func() { <-release })
	doneB := make(chan struct{})
	h.enqueue(b, func() { close(doneB) })
	select {
	case <-doneB:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("tenant B job was delayed by tenant A")
	}
	close(release)
	if err := h.waitForIngestJobs(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestIngestLanePreservesOrderWithinTenant(t *testing.T) {
	h := newLaneHandler()
	db := &storage.DB{}
	var mu sync.Mutex
	var got []int
	var running, overlap int
	for i := 0; i < 50; i++ {
		i := i
		h.enqueue(db, func() {
			mu.Lock()
			running++
			if running > 1 {
				overlap++
			}
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			got = append(got, i)
			running--
			mu.Unlock()
		})
	}
	if err := h.waitForIngestJobs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if overlap != 0 || len(got) != 50 {
		t.Fatalf("overlap=%d len=%d", overlap, len(got))
	}
	for i, v := range got {
		if v != i {
			t.Fatalf("out of order at %d: %v", i, got)
		}
	}
}

func TestEnqueueRecordDeduplicatesInFlight(t *testing.T) {
	h := newLaneHandler()
	db := &storage.DB{}
	release := make(chan struct{})
	runs := 0
	var mu sync.Mutex
	job := func() { mu.Lock(); runs++; mu.Unlock(); <-release }
	if !h.enqueueRecord(db, 7, nil, job) {
		t.Fatal("first enqueue rejected")
	}
	if h.enqueueRecord(db, 7, nil, job) {
		t.Fatal("in-flight record queued twice")
	}
	if !h.enqueueRecord(db, 8, nil, func() {}) {
		t.Fatal("other record rejected")
	}
	close(release)
	if err := h.waitForIngestJobs(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Once finished, the record may be processed again (replay of a failure).
	if !h.enqueueRecord(db, 7, nil, func() {}) {
		t.Fatal("finished record still marked in flight")
	}
	_ = h.waitForIngestJobs(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if runs != 1 {
		t.Fatalf("runs=%d", runs)
	}
}
