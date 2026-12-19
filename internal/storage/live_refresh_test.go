package storage

import (
	"context"
	"testing"
	"time"
)

func TestLiveRefreshPending(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	db := &DB{}
	// Work without a live upload (history, startup) never reports updating.
	release := db.HoldLiveRefresh()
	db.setDerivedBusy(true)
	if db.LiveRefreshPending(now, false) {
		t.Fatal("updating without a live upload")
	}
	db.setDerivedBusy(false)
	db.MarkLiveUpload(now)
	if !db.LiveRefreshPending(now, true) {
		t.Fatal("queued receipt must report updating")
	}
	release()
	release()
	if db.LiveRefreshPending(now, true) {
		t.Fatal("finished work still reports updating")
	}
	if !db.LiveRefreshPending(now, false) {
		t.Fatal("unpublished verdict must report updating")
	}
	if db.LiveRefreshPending(now.Add(LiveRefreshWindow), false) {
		t.Fatal("updating must end with the window")
	}
}

func TestLiveRefreshCoversDerivedPass(t *testing.T) {
	entered, finish := make(chan struct{}), make(chan struct{})
	c := NewTodayDerivedStateCoordinator(nil)
	c.refreshEnergy = func(context.Context, *DB, string, string) bool { return true }
	db := &DB{}
	db.MarkLiveUpload(time.Now())
	rebuild := func([]string) error { close(entered); <-finish; return nil }
	c.Trigger(context.Background(), db, "s", []string{"2026-12-19"}, rebuild, func() string { return "UTC" }, nil)
	// The trigger itself must raise the flag: the ingest job ends right after it.
	if !db.LiveRefreshPending(time.Now(), true) {
		t.Fatal("not updating right after the trigger")
	}
	<-entered
	if !db.LiveRefreshPending(time.Now(), true) {
		t.Fatal("not updating during the pass")
	}
	close(finish)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.WaitForIdle(ctx, db); err != nil {
		t.Fatal(err)
	}
	if db.LiveRefreshPending(time.Now(), true) {
		t.Fatal("still updating after the pass")
	}
}
