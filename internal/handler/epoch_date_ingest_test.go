package handler

import (
	"context"
	"testing"

	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

const epochBatch = `{"data":{"metrics":[{"name":"active_energy","units":"kcal","data":[
{"source":"Watch","date":"1970-01-01 00:00:00 +0000","qty":5},
{"source":"Watch","date":"2026-06-10 08:00:00 +0200","qty":7},
{"source":"Watch","date":"2026-06-10 09:00:00 +0200","qty":9}]}]}}`

func TestParseMetricPayloadDropsEpochDates(t *testing.T) {
	parsed, err := parseMetricPayload([]byte(epochBatch))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Points) != 2 {
		t.Fatalf("points=%d, want 2: %+v", len(parsed.Points), parsed.Points)
	}
	for _, p := range parsed.Points {
		if storage.IsBeforeEarliestPlausibleHealthDate(p.Date) {
			t.Fatalf("epoch point kept: %+v", p)
		}
	}
}

func TestIngestSkipsEpochPointAndStoresRest(t *testing.T) {
	ctx := context.Background()
	dsn := testdb.DSN(t)
	admin, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := testdb.SchemaName("epoch_ingest")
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
	id, err := db.InsertRaw(storage.Record{ContentType: "application/json", Payload: epochBatch, PendingProcessing: true, ProcessingKind: "all"})
	if err != nil {
		t.Fatal(err)
	}
	h := newLaneHandler()
	h.refreshCache = func(*storage.DB, []string, bool) error { return nil }
	if _, _, err := h.processAcceptedRecord(db, id, []byte(epochBatch), "all", false); err != nil {
		t.Fatal(err)
	}
	var total, epoch int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE date < '2000') FROM metric_points WHERE metric_name='active_energy'`).Scan(&total, &epoch); err != nil {
		t.Fatal(err)
	}
	if total != 2 || epoch != 0 {
		t.Fatalf("stored total=%d epoch=%d, want 2 and 0", total, epoch)
	}
}
