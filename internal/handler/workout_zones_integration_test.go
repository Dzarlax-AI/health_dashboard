package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"health-receiver/internal/ctxdb"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

func TestWorkoutZoneIngestSQL(t *testing.T) {
	ctx := context.Background()
	dsn := testdb.DSN(t)
	admin, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := testdb.SchemaName("workout_zone")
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
	if err := db.EnsureAllTables(); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureIndexesContext(ctx); err != nil {
		t.Fatal(err)
	}
	zones, err := health.ParseHRZones("100,120,140,160")
	if err != nil {
		t.Fatal(err)
	}
	input := haeWorkout{ID: "local", Start: "2000-01-01 00:00:00 +0000", End: "2000-01-01 00:08:00 +0000"}
	check := func(z health.HRZones, want *[5]int) {
		t.Helper()
		row, err := convertHAEWorkout(input, z, db.WorkoutZoneSeconds)
		if err != nil {
			t.Fatal(err)
		}
		for i, got := range []*int{row.HRZ1Sec, row.HRZ2Sec, row.HRZ3Sec, row.HRZ4Sec, row.HRZ5Sec} {
			if want == nil && got != nil || want != nil && (got == nil || *got != want[i]) {
				t.Fatalf("zone %d got %v, want %v", i+1, got, want)
			}
		}
	}
	check(zones, nil)
	input.HeartRateData = []hrSample{{Date: "unparseable"}}
	check(zones, &[5]int{})
	// First interval rounds down just below half a second, the second up.
	// The first tied sample contributes zero. Cap the long gap at 300s.
	input.HeartRateData = append(input.HeartRateData,
		hrSample{Date: "2000-01-01 00:00:01 +0000", Avg: 120},
		hrSample{Date: "2000-01-01 00:00:00 +0000", Avg: 90},
		hrSample{Date: "2000-01-01 00:00:00.499999999 +0000", Avg: 100},
		hrSample{Date: "2000-01-01 00:00:01 +0000", Avg: 140},
		hrSample{Date: "2000-01-01 00:07:59 +0000", Avg: 160})
	check(zones, &[5]int{0, 1, 0, 300, 1})
	check(health.HRZones{}, nil)
	input.End = "2000-01-01 00:07:58 +0000"
	check(zones, &[5]int{0, 1, 0, 300, 0})

	payload, err := json.Marshal([]haeWorkout{input})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/health/workouts", bytes.NewReader(payload))
	rec := httptest.NewRecorder()
	h := &Handler{hrZones: zones}
	h.workouts(rec, req.WithContext(ctxdb.WithDB(req.Context(), db, schema)))
	h.jobsWG.Wait()
	var response struct{ Ingested, Failed int }
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != http.StatusOK || response.Ingested != 1 || response.Failed != 0 {
		t.Fatalf("ingest status=%d response=%+v err=%v", rec.Code, response, err)
	}
	var persisted [5]int
	err = pool.QueryRow(ctx, `SELECT array[hr_z1_sec,hr_z2_sec,hr_z3_sec,hr_z4_sec,hr_z5_sec] FROM workouts WHERE external_id=$1`, input.ID).Scan(&persisted)
	if err != nil || persisted != [5]int{0, 1, 0, 300, 0} {
		t.Fatalf("saved zone seconds %v, err %v", persisted, err)
	}
	post := func(body string) (ingested int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/health/workouts", bytes.NewReader([]byte(body)))
		rec := httptest.NewRecorder()
		h.workouts(rec, req.WithContext(ctxdb.WithDB(req.Context(), db, schema)))
		var response struct{ Ingested, Failed int }
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || rec.Code != http.StatusOK || response.Failed != 0 {
			t.Fatalf("status=%d body=%s err=%v", rec.Code, rec.Body, err)
		}
		return response.Ingested
	}
	row := func(id string) (name, status string) {
		t.Helper()
		_ = pool.QueryRow(ctx, `SELECT name FROM workouts WHERE external_id=$1`, id).Scan(&name)
		if err := pool.QueryRow(ctx, `SELECT processing_status FROM health_records ORDER BY id DESC LIMIT 1`).Scan(&status); err != nil {
			t.Fatal(err)
		}
		return name, status
	}
	body := func(id, name string) string {
		return `[{"id":"` + id + `","name":"` + name + `","start":"2000-01-02 00:00:00 +0000","end":"2000-01-02 00:10:00 +0000","duration":600}]`
	}

	// A held cache journal (as during a history recomputation) delays the rows,
	// never the answer.
	tx, err := admin.Begin(ctx) // not from the small tenant test pool
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if tag, err := tx.Exec(ctx, `SELECT 1 FROM `+schema+`.settings WHERE key='_cache_maintenance_v1' FOR UPDATE`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lock journal: %v rows=%d", err, tag.RowsAffected())
	}
	if got := post(body("busy", "Run")); got != 1 {
		t.Fatalf("ingested %d while the journal is held", got)
	}
	if name, status := row("busy"); name != "" || status != "pending" {
		t.Fatalf("while held: name=%q status=%q", name, status)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	h.jobsWG.Wait()
	if name, status := row("busy"); name != "Run" || status != "complete" {
		t.Fatalf("after release: name=%q status=%q", name, status)
	}

	// A receipt left pending is replayed as workouts and never undoes a newer one.
	insert := func(payload string) int64 {
		t.Helper()
		id, err := db.InsertRaw(storage.Record{Payload: payload, PendingProcessing: true, ProcessingKind: workoutsProcessingKind})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	insert(body("lost", "Walk"))
	insert(body("busy", "Old"))
	if post(body("busy", "New")) != 1 {
		t.Fatal("newer upload not accepted")
	}
	h.jobsWG.Wait()
	if queued := h.replayPending(ctx, db); queued != 2 {
		t.Fatalf("replayed %d receipts, want 2", queued)
	}
	if name, _ := row("lost"); name != "Walk" {
		t.Fatalf("replayed workout = %q", name)
	}
	if name, _ := row("busy"); name != "New" {
		t.Fatalf("old receipt replaced the newer workout: %q", name)
	}
	var pending int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM health_records WHERE processing_status<>'complete'`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("unfinished receipts %d (%v)", pending, err)
	}

	// Values the database would always refuse are counted at once and never
	// replayed; one the request cannot foresee ends as failed, not pending.
	for _, bad := range []string{
		`[{"id":"bad","name":"Run","start":"2000-01-02 00:10:00 +0000","end":"2000-01-02 00:00:00 +0000"}]`,
		`[{"id":"bad","name":"R\u0000n","start":"2000-01-02 00:00:00 +0000","end":"2000-01-02 00:10:00 +0000"}]`,
	} {
		rec := httptest.NewRecorder()
		h.workouts(rec, httptest.NewRequest(http.MethodPost, "/health/workouts", strings.NewReader(bad)).WithContext(ctxdb.WithDB(ctx, db, schema)))
		if !strings.Contains(rec.Body.String(), `"failed":1`) || !strings.Contains(rec.Body.String(), `"ingested":0`) {
			t.Fatalf("invalid workout answered %s", rec.Body)
		}
		if name, status := row("bad"); name != "" || status != "complete" {
			t.Fatalf("invalid workout: name=%q status=%q", name, status)
		}
	}
	post(`[{"id":"huge","name":"Run","start":"2000-01-02 00:00:00 +0000","end":"2000-01-02 00:10:00 +0000","stepCount":[{"qty":9000000000}]},` + body("good", "Run")[1:])
	h.jobsWG.Wait()
	if name, status := row("good"); name != "Run" || status != "failed" {
		t.Fatalf("receipt with a refused value: good=%q status=%q", name, status)
	}
	if queued := h.replayPending(ctx, db); queued != 0 {
		t.Fatalf("a refused value is replayed (%d)", queued)
	}
}
