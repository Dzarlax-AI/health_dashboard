package handler

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"

	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

// captureLog redirects the standard logger and restores the previous writer
// when the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &buf
}

func TestEpochDropsSummaryHasNoClientText(t *testing.T) {
	body := []byte(`{"data":{"metrics":[{"name":"active_energy","units":"kcal","data":[
		{"date":"1970-01-01 00:00:00 +0000","qty":1,"source":"SECRET-SOURCE"},
		{"date":"1970-01-01 00:01:00 +0000","qty":2,"source":"SECRET-SOURCE"},
		{"date":"2026-01-01 00:00:00 +0000","qty":3,"source":"Watch"}]},
		{"name":"evil\nFORGED LINE","units":"x","data":[
		{"date":"1970-01-01 00:00:00 +0000","qty":1,"source":"s"}]}]}}`)
	buf := captureLog(t)
	parsed, err := parseMetricPayload(body)
	if err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("the parser must not log, got:\n%s", buf.String())
	}
	logImplausibleDrops(parsed.ImplausibleDrops)
	out := buf.String()
	if got := strings.Count(out, "\n"); got != 1 || strings.Count(out, "[QUALITY]") != 1 {
		t.Fatalf("want exactly one summary line, got:\n%s", out)
	}
	if !strings.Contains(out, "3 points (active_energy=2,other=1)") {
		t.Fatalf("summary lacks the expected counts:\n%s", out)
	}
	for _, leaked := range []string{"SECRET-SOURCE", "FORGED", "evil", "1970-01-01 00"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("log leaks client text %q:\n%s", leaked, out)
		}
	}
}

func TestMalformedTimestampStillFailsSleepCandidateValidation(t *testing.T) {
	valid := func(date string) []byte {
		return []byte(`{"data":{"metrics":[{"name":"active_energy","units":"kcal","data":[
			{"date":"` + date + `","qty":1,"source":"Watch"},
			{"date":"2026-01-01 00:00:00 +0000","qty":3,"source":"Watch"}]}]}}`)
	}
	if err := validateSleepCandidateMetrics(valid("1970-01-01 00:00:00 +0000")); err != nil {
		t.Fatalf("a well-formed epoch timestamp is skipped, not rejected: %v", err)
	}
	for _, date := range []string{"1970-01-01junk", "1970-01-01 00:00:00 junk", "1970-01-01 00:00:00 +9999"} {
		if err := validateSleepCandidateMetrics(valid(date)); err == nil {
			t.Fatalf("malformed timestamp %q must still fail validation", date)
		}
	}
}

func TestMixedIntakeLogsOneSummaryLine(t *testing.T) {
	ctx := context.Background()
	dsn := testdb.DSN(t)
	admin, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := testdb.SchemaName("epoch_log")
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
	// An epoch heart_rate with Avg 0 fails both the date and the range check; the
	// date filter runs first so the range filter never logs it.
	mixed := `{"data":{"metrics":[
		{"name":"heart_rate","units":"count/min","data":[{"source":"Watch","date":"1970-01-01 00:00:00 +0000","Avg":0}]},
		{"name":"active_energy","units":"kcal","data":[
		{"source":"Watch","date":"1970-01-01 00:00:00 +0000","qty":5},
		{"source":"Watch","date":"2026-06-10 08:00:00 +0200","qty":7}]}]}}`
	id, err := db.InsertRaw(storage.Record{ContentType: "application/json", Payload: mixed, PendingProcessing: true, ProcessingKind: "all"})
	if err != nil {
		t.Fatal(err)
	}
	h := newLaneHandler()
	h.refreshCache = func(*storage.DB, []string, bool) error { return nil }
	buf := captureLog(t)
	body := []byte(mixed)
	// The mixed sleep-candidate path parses the same body for intake validation,
	// again for worker validation, and once more where the record is stored.
	for i := 0; i < 2; i++ {
		if err := validateSleepCandidateMetrics(body); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := h.processAcceptedRecord(db, id, body, "all", false); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(buf.String(), "[QUALITY]"); got != 1 {
		t.Fatalf("want exactly one quality line across all parses, got %d:\n%s", got, buf.String())
	}
	if !strings.Contains(buf.String(), "[QUALITY] dropped before") || !strings.Contains(buf.String(), "2 points (active_energy=1,heart_rate=1)") {
		t.Fatalf("unexpected summary:\n%s", buf.String())
	}
}
