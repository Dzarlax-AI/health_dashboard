package handler

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

func rhrPayload(points ...[2]any) string {
	var data []string
	for _, p := range points {
		data = append(data, fmt.Sprintf(`{"source":"Watch","date":%q,"qty":%v}`, p[0], p[1]))
	}
	return `{"data":{"metrics":[{"name":"resting_heart_rate","units":"bpm","data":[` + strings.Join(data, ",") + `]}]}}`
}

// A record that could not be queued stays pending and is processed by replay.
func TestPendingReplayProcessesRecordRefusedByFullLane(t *testing.T) {
	ctx, db, insert, status := replayFixture(t)
	id := insert(10 * time.Minute)
	h := newLaneHandler()
	h.refreshCache = func(*storage.DB, []string, bool) error { return nil }
	release := make(chan struct{})
	h.enqueue(db, func() { <-release })
	for i := 0; i < jobQueueSize; i++ {
		h.enqueue(db, func() {})
	}
	if h.enqueueRecord(db, id, nil, h.processRecordJob(db, id, []byte(replayPayload), "all", syncPart{}, false)) {
		t.Fatal("record queued on a full lane")
	}
	close(release)
	_ = h.waitForIngestJobs(ctx)
	if status(id) != "pending" {
		t.Fatalf("status=%s", status(id))
	}
	if n := h.replayPending(ctx, db); n != 1 {
		t.Fatalf("replay queued %d, want 1", n)
	}
	_ = h.waitForIngestJobs(ctx)
	if status(id) != "complete" {
		t.Fatalf("status=%s", status(id))
	}
}

// Older record A fails and stays pending, newer record B stores a value for the
// same key; replaying A must keep B's value but still fill keys B never wrote.
func TestPendingReplayDoesNotOverwriteNewerReceipt(t *testing.T) {
	ctx := context.Background()
	dsn := testdb.DSN(t)
	admin, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := testdb.SchemaName("replay_order")
	if err := testdb.CreateSchema(ctx, admin, schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := testdb.DropSchema(ctx, admin, schema); err != nil {
			t.Error(err)
		}
	}()
	pool, err := testdb.NewPool(ctx, dsn, schema)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := storage.NewFromPool(pool)
	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		t.Fatal(err)
	}

	const conflict, empty = "2026-06-10 07:00:00 +0200", "2026-06-10 08:00:00 +0200"
	raw := func(payload string, age time.Duration) int64 {
		id, err := db.InsertRaw(storage.Record{ContentType: "application/json", Payload: payload, PendingProcessing: true, ProcessingKind: "all"})
		if err != nil {
			t.Fatal(err)
		}
		if age > 0 {
			if _, err := pool.Exec(ctx, `UPDATE health_records SET received_at = NOW() - make_interval(secs => $2) WHERE id=$1`, id, age.Seconds()); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	a := raw(rhrPayload([2]any{conflict, 52}, [2]any{empty, 53}), 10*time.Minute)
	bPayload := rhrPayload([2]any{conflict, 61})
	b := raw(bPayload, 0)

	h := newLaneHandler()
	h.refreshCache = func(*storage.DB, []string, bool) error { return nil }
	if _, _, err := h.processAcceptedRecord(db, b, []byte(bPayload), "all", false); err != nil {
		t.Fatal(err)
	}
	if n := h.replayPending(ctx, db); n != 1 {
		t.Fatalf("replay queued %d, want 1 (record A)", n)
	}
	_ = h.waitForIngestJobs(ctx)

	var status string
	if err := pool.QueryRow(ctx, `SELECT processing_status FROM health_records WHERE id=$1`, a).Scan(&status); err != nil || status != "complete" {
		t.Fatalf("A status=%s err=%v", status, err)
	}
	qtyAt := func(date string) float64 {
		var qty float64
		if err := pool.QueryRow(ctx, `SELECT qty FROM metric_points WHERE metric_name='resting_heart_rate' AND date=$1`, date).Scan(&qty); err != nil {
			t.Fatalf("%s: %v", date, err)
		}
		return qty
	}
	if got := qtyAt(conflict); got != 61 {
		t.Fatalf("conflicting key qty=%v, want newer receipt's 61", got)
	}
	if got := qtyAt(empty); got != 53 {
		t.Fatalf("empty key qty=%v, want replay to fill 53", got)
	}
}

func TestPendingReplayNightInputsInvalidateReadiness(t *testing.T) {
	for _, metric := range []string{"heart_rate", "heart_rate_variability", "night_sleep_total"} {
		if !affectsReadiness([]storage.MetricPoint{{MetricName: metric}}) {
			t.Errorf("late %s must invalidate readiness", metric)
		}
	}
	if affectsReadiness([]storage.MetricPoint{{MetricName: "step_count"}}) {
		t.Error("step-only replay triggered readiness")
	}
}
