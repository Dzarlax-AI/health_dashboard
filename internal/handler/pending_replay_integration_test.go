package handler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

const replayPayload = `{"data":{"metrics":[{"name":"step_count","units":"count","data":[{"source":"Watch","date":"2026-06-10 09:00:00 +0200","qty":120}]}]}}`

func replayFixture(t *testing.T) (context.Context, *storage.DB, func(age time.Duration) int64, func(int64) string) {
	t.Helper()
	ctx := context.Background()
	dsn := testdb.DSN(t)
	admin, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := testdb.SchemaName("pending_replay")
	if err := testdb.CreateSchema(ctx, admin, schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := testdb.DropSchema(ctx, admin, schema); err != nil {
			t.Error(err)
		}
	})
	pool, err := testdb.NewPool(ctx, dsn, schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := storage.NewFromPool(pool)
	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		t.Fatal(err)
	}
	insert := func(age time.Duration) int64 {
		id, err := db.InsertRaw(storage.Record{ContentType: "application/json", Payload: replayPayload, PendingProcessing: true, ProcessingKind: "all"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE health_records SET received_at = NOW() - make_interval(secs => $2) WHERE id=$1`, id, age.Seconds()); err != nil {
			t.Fatal(err)
		}
		return id
	}
	status := func(id int64) string {
		var s string
		if err := pool.QueryRow(ctx, `SELECT processing_status FROM health_records WHERE id=$1`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	return ctx, db, insert, status
}

// A record left pending (simulated failed processing) is processed by the
// replay ticker without a restart; a fresh record is left to the live worker.
func TestPendingReplayTickerProcessesStrandedRecord(t *testing.T) {
	ctx, db, insert, status := replayFixture(t)
	stranded := insert(10 * time.Minute)
	fresh := insert(0)
	var notified atomic.Int32
	h := newLaneHandler()
	h.replayInterval = 40 * time.Millisecond
	h.replayGrace = time.Minute
	h.refreshCache = func(*storage.DB, []string, bool) error { return nil }
	h.onNewData = func(_ *storage.DB, _ []string, ready bool) {
		if ready {
			notified.Add(1)
		}
	}
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { h.replayTenantLoop(rctx, db); close(done) }()
	deadline := time.Now().Add(10 * time.Second)
	for status(stranded) != "complete" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if status(stranded) != "complete" {
		t.Fatal("stranded record was not replayed")
	}
	_ = h.waitForIngestJobs(ctx)
	if status(fresh) != "pending" {
		t.Fatal("record inside grace period was replayed")
	}
	if notified.Load() == 0 {
		t.Fatal("replay did not drive the post-ingest refresh path")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("replay loop did not stop on context cancel")
	}
}

// A record already queued or running is never processed a second time.
func TestPendingReplaySkipsInFlightRecord(t *testing.T) {
	ctx, db, insert, status := replayFixture(t)
	id := insert(10 * time.Minute)
	h := newLaneHandler()
	h.refreshCache = func(*storage.DB, []string, bool) error { return nil }
	release := make(chan struct{})
	var runs atomic.Int32
	if !h.enqueueRecord(db, id, nil, func() { runs.Add(1); <-release }) {
		t.Fatal("enqueue rejected")
	}
	if n := h.replayPending(ctx, db); n != 0 {
		t.Fatalf("replay queued %d in-flight records", n)
	}
	close(release)
	_ = h.waitForIngestJobs(ctx)
	if runs.Load() != 1 || status(id) != "pending" {
		t.Fatalf("runs=%d status=%s", runs.Load(), status(id))
	}
	// Once the original job is gone the stranded record is picked up.
	if n := h.replayPending(ctx, db); n != 1 {
		t.Fatalf("replay queued %d, want 1", n)
	}
	_ = h.waitForIngestJobs(ctx)
	if status(id) != "complete" {
		t.Fatalf("status=%s", status(id))
	}
}

// Replay pages past the page size instead of capping per process lifetime.
func TestPendingReplayPagesPastOnePage(t *testing.T) {
	ctx, db, insert, status := replayFixture(t)
	n := pendingReplayPage + 5
	ids := make([]int64, n)
	for i := range ids {
		ids[i] = insert(10 * time.Minute)
	}
	h := newLaneHandler()
	h.refreshCache = func(*storage.DB, []string, bool) error { return nil }
	if got := h.replayPending(ctx, db); got != n {
		t.Fatalf("queued %d, want %d", got, n)
	}
	_ = h.waitForIngestJobs(ctx)
	for _, id := range []int64{ids[0], ids[n-1]} {
		if status(id) != "complete" {
			t.Fatalf("record %d status %s", id, status(id))
		}
	}
}
