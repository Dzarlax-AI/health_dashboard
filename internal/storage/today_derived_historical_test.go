package storage

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"
)

// Plan O7 A3 / D9: passes that include dirty dates older than 30 days start
// at most once per K; recent dates are repaired at once and nothing is lost.
func TestHistoricalRepairPassesAreRateLimited(t *testing.T) {
	const interval = 150 * time.Millisecond
	c := testTodayCoordinator()
	c.SetHistoricalRepairInterval(interval)
	db := &DB{}
	today := time.Now().UTC()
	recent := today.Format(isoDate)
	var mu sync.Mutex
	var historicalPasses int
	derivedOld := map[string]bool{}
	recentSeen := make(chan struct{}, 1024)
	derive := func(dates []string) error {
		mu.Lock()
		defer mu.Unlock()
		old := false
		for _, date := range dates {
			if date == recent {
				recentSeen <- struct{}{}
			} else {
				old = true
				derivedOld[date] = true
			}
		}
		if old {
			historicalPasses++
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := time.Now()
	const triggers = 60
	for i := 0; i < triggers; i++ {
		old := today.AddDate(-1, 0, -i).Format(isoDate) // one historical date per chunk
		c.TriggerRefresh(ctx, db, "health", TodayDerivedRefresh{Dates: []string{old}, CacheReady: true}, nil, derive, todayTimezone, nil)
		// A regular sync between history chunks is repaired without waiting.
		c.TriggerRefresh(ctx, db, "health", TodayDerivedRefresh{Dates: []string{recent}, CacheReady: true}, nil, derive, todayTimezone, nil)
		select {
		case <-recentSeen:
		case <-time.After(interval / 2):
			t.Fatalf("trigger %d: a recent date waited for the historical rate limit", i)
		}
		time.Sleep(10 * time.Millisecond)
	}
	duration := time.Since(started)
	// Every deferred historical date is eventually repaired.
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		done := len(derivedOld) == triggers
		mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("historical dates lost: repaired %d of %d", len(derivedOld), triggers)
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	passes := historicalPasses
	mu.Unlock()
	limit := int(math.Ceil(float64(duration+interval)/float64(interval))) + 1
	if passes > limit || passes < 2 {
		t.Fatalf("historical passes = %d over %s, want 2..%d", passes, duration, limit)
	}
}

// Without the setting (default), every pass takes every date, as before.
func TestHistoricalRepairLimitDisabledByDefault(t *testing.T) {
	c := testTodayCoordinator()
	db := &DB{}
	old := time.Now().UTC().AddDate(-1, 0, 0).Format(isoDate)
	seen := make(chan []string, 4)
	derive := func(dates []string) error { seen <- append([]string(nil), dates...); return nil }
	for i := 0; i < 2; i++ {
		c.TriggerRefresh(context.Background(), db, "health", TodayDerivedRefresh{Dates: []string{old}, CacheReady: true}, nil, derive, todayTimezone, nil)
		select {
		case dates := <-seen:
			if len(dates) != 1 || dates[0] != old {
				t.Fatalf("pass %d dates = %v", i, dates)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("pass %d did not run", i)
		}
	}
}

// A held-back historical date stays in the durable journal (a restart would
// still repair it) and is completed by the deferred pass.
func TestHistoricalRepairDeferralKeepsJournalEntry(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const interval = 300 * time.Millisecond
	c := testTodayCoordinator()
	c.SetHistoricalRepairInterval(interval)
	today := time.Now().UTC()
	first := today.AddDate(-2, 0, 0).Format(isoDate)
	second := today.AddDate(-2, 0, 1).Format(isoDate)
	passes := make(chan []string, 8)
	derive := func(dates []string) error { passes <- append([]string(nil), dates...); return nil }
	rebuild := func([]string) error { return nil }
	waitPass := func() []string {
		select {
		case dates := <-passes:
			return dates
		case <-time.After(5 * time.Second):
			t.Fatal("no coordinator pass")
			return nil
		}
	}
	if err := db.MarkCacheDirty(ctx, []string{first}); err != nil {
		t.Fatal(err)
	}
	c.TriggerRefresh(ctx, db, "health", TodayDerivedRefresh{Dates: []string{first}}, rebuild, derive, todayTimezone, nil)
	if dates := waitPass(); len(dates) != 1 || dates[0] != first {
		t.Fatalf("first pass = %v", dates)
	}
	if err := c.WaitForIdle(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, dirty := dirtyDates(t, db)[first]; dirty {
		t.Fatal("first historical date not completed")
	}
	if err := db.MarkCacheDirty(ctx, []string{second}); err != nil {
		t.Fatal(err)
	}
	c.TriggerRefresh(ctx, db, "health", TodayDerivedRefresh{Dates: []string{second}}, rebuild, derive, todayTimezone, nil)
	if dates := waitPass(); len(dates) != 0 {
		t.Fatalf("pass inside the interval repaired historical dates %v", dates)
	}
	if err := c.WaitForIdle(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, dirty := dirtyDates(t, db)[second]; !dirty {
		t.Fatal("deferred historical date was completed in the journal without a repair")
	}
	if dates := waitPass(); len(dates) != 1 || dates[0] != second {
		t.Fatalf("deferred pass = %v", dates)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, dirty := dirtyDates(t, db)[second]; !dirty {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("deferred pass did not complete the journal entry")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
