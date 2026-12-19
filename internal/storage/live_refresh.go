package storage

import (
	"sync"
	"time"
)

// LiveRefreshWindow bounds how long after a live upload Today may be reported
// as updating, so a failing pass never keeps clients polling fast.
const LiveRefreshWindow = 3 * time.Minute

// liveRefresh tracks, in this process only, whether values of a just accepted
// live upload can still change Today: the receipt is being processed, the
// derived-state worker is busy, or the day's verdict is not published yet.
// After a restart it is empty and clients keep their ordinary cadence.
type liveRefresh struct {
	mu         sync.Mutex
	acceptedAt time.Time
	ingest     int
	derived    bool
}

// MarkLiveUpload records an accepted live upload. Call it before the upload is
// acknowledged: clients re-read Today as soon as they get the answer. History
// uploads never call it.
func (s *DB) MarkLiveUpload(now time.Time) {
	if s == nil {
		return
	}
	s.live.mu.Lock()
	s.live.acceptedAt = now
	s.live.mu.Unlock()
}

// HoldLiveRefresh marks ingest work as queued or running until the returned
// function is called; calling it again does nothing.
func (s *DB) HoldLiveRefresh() func() {
	if s == nil {
		return func() {}
	}
	s.live.mu.Lock()
	s.live.ingest++
	s.live.mu.Unlock()
	return sync.OnceFunc(func() {
		s.live.mu.Lock()
		s.live.ingest--
		s.live.mu.Unlock()
	})
}

func (s *DB) setDerivedBusy(busy bool) {
	if s == nil {
		return
	}
	s.live.mu.Lock()
	s.live.derived = busy
	s.live.mu.Unlock()
}

// LiveRefreshPending reports whether Today is still being updated from a live
// upload accepted within LiveRefreshWindow. published tells whether the
// verdict being served belongs to the current inputs.
func (s *DB) LiveRefreshPending(now time.Time, published bool) bool {
	if s == nil {
		return false
	}
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	if s.live.acceptedAt.IsZero() || now.Sub(s.live.acceptedAt) >= LiveRefreshWindow {
		return false
	}
	return s.live.ingest > 0 || s.live.derived || !published
}
