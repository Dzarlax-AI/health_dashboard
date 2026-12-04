package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"health-receiver/internal/storage"
)

type fakeSleepTimers struct {
	mu        sync.Mutex
	durations []time.Duration
	fire      chan chan time.Time
}

func (f *fakeSleepTimers) newTimer(d time.Duration) (<-chan time.Time, func()) {
	ch := make(chan time.Time, 1)
	f.mu.Lock()
	f.durations = append(f.durations, d)
	f.mu.Unlock()
	f.fire <- ch
	return ch, func() {}
}

func (f *fakeSleepTimers) last() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.durations[len(f.durations)-1]
}

func TestSleepRolloutScheduleIntervalsWakeAndFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	timers := &fakeSleepTimers{fire: make(chan chan time.Time, 8)}
	wake := newSleepWake()
	var mu sync.Mutex
	var fresh []bool
	work := []bool{true, false, false, false} // busy, then idle, wake pass, tick pass
	calls := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		sleepRolloutSchedule(ctx, wake.ch, timers.newTimer, func(f bool) bool {
			mu.Lock()
			defer mu.Unlock()
			fresh = append(fresh, f)
			w := false
			if calls < len(work) {
				w = work[calls]
			}
			calls++
			return w
		})
	}()
	next := func() chan time.Time {
		select {
		case ch := <-timers.fire:
			return ch
		case <-time.After(time.Second):
			t.Fatal("scheduler did not arm a timer")
			return nil
		}
	}
	tick := next() // pass 0 found work
	if timers.last() != sleepRolloutBusyInterval {
		t.Fatalf("after work interval=%v", timers.last())
	}
	tick <- time.Now() // missed-signal fallback: plain timer drives next pass
	next()
	if timers.last() != sleepRolloutIdleInterval {
		t.Fatalf("idle interval=%v", timers.last())
	}
	wake.Notify() // wake pass runs without waiting for the 15 s timer
	next()
	mu.Lock()
	got := append([]bool(nil), fresh...)
	mu.Unlock()
	if len(got) != 3 || got[0] || got[1] || !got[2] {
		t.Fatalf("fresh flags=%v", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("scheduler did not stop")
	}
}

func TestSleepWakeNotifyNeverBlocks(t *testing.T) {
	w := newSleepWake()
	for range 100 {
		w.Notify()
	}
	if len(w.ch) != 1 {
		t.Fatalf("pending=%d", len(w.ch))
	}
}

func TestSleepModeCacheTTLAndForce(t *testing.T) {
	c := &sleepModeCache{}
	reads := 0
	read := func() (string, error) { reads++; return "prepare", nil }
	base := time.Unix(1000, 0)
	key := new(storage.DB)
	c.get(key, base, false, read)
	c.get(key, base.Add(59*time.Second), false, read)
	if reads != 1 {
		t.Fatalf("reads within TTL=%d", reads)
	}
	c.get(key, base.Add(59*time.Second), true, read)
	if reads != 2 {
		t.Fatalf("force must bypass cache, reads=%d", reads)
	}
	c.get(key, base.Add(59*time.Second+60*time.Second), false, read)
	if reads != 3 {
		t.Fatalf("expired entry must refresh, reads=%d", reads)
	}
	failing := func() (string, error) { reads++; return "", errors.New("transient") }
	if got := c.get(key, base.Add(200*time.Second), true, failing); got != "off" {
		t.Fatalf("failed read mode=%q, want off", got)
	}
	c.get(key, base.Add(201*time.Second), false, read)
	if reads != 5 {
		t.Fatalf("failed read must not be cached, reads=%d", reads)
	}
	c.retain(map[string]*storage.DB{})
	if len(c.entries) != 0 {
		t.Fatalf("retain must drop inactive pools, entries=%d", len(c.entries))
	}
}
