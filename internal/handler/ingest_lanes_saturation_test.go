package handler

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"health-receiver/internal/storage"
)

// A record that cannot be queued (full lane or closing) is refused, not run
// outside the lane, and does not stay marked in flight.
func TestEnqueueRecordRefusedWhenLaneFullOrClosing(t *testing.T) {
	h := newLaneHandler()
	db := &storage.DB{}
	release := make(chan struct{})
	var running, overlap atomic.Int32
	h.enqueue(db, func() { // occupies the lane
		if running.Add(1) > 1 {
			overlap.Add(1)
		}
		<-release
		running.Add(-1)
	})
	for i := 0; i < jobQueueSize; i++ {
		h.enqueue(db, func() {})
	}
	var ran atomic.Bool
	if h.enqueueRecord(db, 1, nil, func() { ran.Store(true) }) {
		t.Fatal("record queued on a full lane")
	}
	if _, loaded := h.inflight.Load(inflightKey{db: db, id: 1}); loaded {
		t.Fatal("refused record still marked in flight")
	}
	// Non-droppable work is accepted beyond the cap and still runs on the lane.
	flushed := make(chan struct{})
	h.enqueue(db, func() { close(flushed) })
	close(release)
	<-flushed
	if err := h.waitForIngestJobs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ran.Load() || overlap.Load() != 0 {
		t.Fatalf("ran=%v overlap=%d", ran.Load(), overlap.Load())
	}
	h.closing.Store(true)
	if h.enqueueRecord(db, 2, nil, func() { ran.Store(true) }) || ran.Load() {
		t.Fatal("record queued while closing")
	}
	// Session flushes still run on the lane during shutdown.
	done := make(chan struct{})
	h.enqueue(db, func() { close(done) })
	<-done
}

// Under saturation every tenant stays FIFO and at most maxIngestConcurrency
// lanes run at once.
func TestIngestLanesSaturationKeepsFIFOAndConcurrencyBound(t *testing.T) {
	h := newLaneHandler()
	const tenants, perTenant = 10, 20
	var cur, peak atomic.Int32
	var mu sync.Mutex
	got := make(map[int][]int)
	for ti := 0; ti < tenants; ti++ {
		db := &storage.DB{}
		for j := 0; j < perTenant; j++ {
			ti, j := ti, j
			h.enqueue(db, func() {
				n := cur.Add(1)
				for {
					p := peak.Load()
					if n <= p || peak.CompareAndSwap(p, n) {
						break
					}
				}
				time.Sleep(time.Millisecond)
				mu.Lock()
				got[ti] = append(got[ti], j)
				mu.Unlock()
				cur.Add(-1)
			})
		}
	}
	if err := h.waitForIngestJobs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if peak.Load() > maxIngestConcurrency {
		t.Fatalf("peak concurrency %d > %d", peak.Load(), maxIngestConcurrency)
	}
	for ti := 0; ti < tenants; ti++ {
		for j, v := range got[ti] {
			if v != j {
				t.Fatalf("tenant %d out of order: %v", ti, got[ti])
			}
		}
		if len(got[ti]) != perTenant {
			t.Fatalf("tenant %d ran %d jobs", ti, len(got[ti]))
		}
	}
}
