package handler

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

// periodJSON is a complete period for wakeDate over the tenant-local
// noon-to-noon window (UTC in these tests).
func periodJSON(wake string) string { return periodJSONGen(wake, "g1") }

func periodJSONGen(wake, generation string) string {
	d, err := time.Parse("2006-01-02", wake)
	if err != nil {
		panic(err)
	}
	end := d.Add(12 * time.Hour)
	start := end.AddDate(0, 0, -1)
	return fmt.Sprintf(`{"wake_date":%q,"source_epoch":"e1","capture_completeness":"complete","sync_generation":%q,"covered_interval_start":%q,"covered_interval_end":%q}`,
		wake, generation, start.Format(time.RFC3339), end.Format(time.RFC3339))
}

// episodeJSON is a 6h episode ending 05:00 on its wake date.
func episodeJSON(wake string) string { return episodeJSONGen(wake, "g1") }

func episodeJSONGen(wake, generation string) string {
	d, err := time.Parse("2006-01-02", wake)
	if err != nil {
		panic(err)
	}
	end := d.Add(5 * time.Hour)
	return fmt.Sprintf(`{"wake_date":%q,"source":"Watch","source_epoch":"e1","sync_generation":%q,"start":%q,"end":%q}`,
		wake, generation, end.Add(-6*time.Hour).Format(time.RFC3339), end.Format(time.RFC3339))
}

func sleepUpload(periods, episodes []string) string {
	return `{"data":{"metrics":[{"name":"step_count","units":"count","data":[{"source":"Watch","date":"2026-06-10 08:00:00 +0000","qty":10}]}],` +
		`"sleep_period_coverage":[` + strings.Join(periods, ",") + `],"completed_sleep_episodes":[` + strings.Join(episodes, ",") + `]}}`
}

func TestParseMetricPayloadDropsEpochSleepCoverageKeepsValid(t *testing.T) {
	body := sleepUpload(
		[]string{periodJSON("1970-01-01"), periodJSON("2026-06-10")},
		[]string{episodeJSON("1970-01-01"), episodeJSON("2026-06-10")})
	parsed, err := parseMetricPayload([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.SleepPeriodCoverageErr) != 0 {
		t.Fatalf("coverage errors: %v", parsed.SleepPeriodCoverageErr)
	}
	if len(parsed.SleepPeriodCoverage) != 1 || parsed.SleepPeriodCoverage[0].WakeDate != "2026-06-10" {
		t.Fatalf("coverage = %+v", parsed.SleepPeriodCoverage)
	}
	if len(parsed.CompletedSleepEpisodes) != 1 || len(parsed.CompletedSleepEpisodes["2026-06-10"]) != 1 {
		t.Fatalf("episodes = %+v", parsed.CompletedSleepEpisodes)
	}
}

// A stray epoch episode without an epoch period must not be dropped silently:
// that would make the valid period look complete with zero episodes.
func TestParseMetricPayloadKeepsStrayEpochEpisodeForValidation(t *testing.T) {
	body := sleepUpload([]string{periodJSON("2026-06-10")}, []string{episodeJSON("1970-01-01")})
	parsed, err := parseMetricPayload([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.SleepPeriodCoverageErr) == 0 {
		t.Fatal("stray epoch episode was dropped without a validation error")
	}
	if len(parsed.SleepPeriodCoverage) != 0 {
		t.Fatalf("period accepted with a rejected episode: %+v", parsed.SleepPeriodCoverage)
	}
}

func epochSleepFixture(t *testing.T) (context.Context, *storage.DB, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	dsn := testdb.DSN(t)
	admin, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := testdb.SchemaName("epoch_sleep")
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
	return ctx, db, pool
}

func processUpload(t *testing.T, db *storage.DB, body string) error {
	t.Helper()
	id, err := db.InsertRaw(storage.Record{ContentType: "application/json", Payload: body, PendingProcessing: true, ProcessingKind: "all"})
	if err != nil {
		t.Fatal(err)
	}
	h := newLaneHandler()
	h.refreshCache = func(*storage.DB, []string, bool) error { return nil }
	_, _, err = h.processAcceptedRecord(db, id, []byte(body), "all", false)
	return err
}

func savedEpisodes(t *testing.T, ctx context.Context, pool *pgxpool.Pool, wake string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT episode_id FROM completed_sleep_episode WHERE wake_date=$1 ORDER BY episode_id`, wake)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func TestIngestStrayEpochEpisodeKeepsSavedNight(t *testing.T) {
	ctx, db, pool := epochSleepFixture(t)
	good := sleepUpload([]string{periodJSON("2026-06-10")}, []string{episodeJSON("2026-06-10")})
	if err := processUpload(t, db, good); err != nil {
		t.Fatal(err)
	}
	before := savedEpisodes(t, ctx, pool, "2026-06-10")
	if len(before) != 1 {
		t.Fatalf("seeded episodes = %v, want 1", before)
	}

	bad := sleepUpload([]string{periodJSON("2026-06-10")}, []string{episodeJSON("1970-01-01")})
	if err := processUpload(t, db, bad); err != nil {
		t.Fatalf("upload must still be accepted: %v", err)
	}
	after := savedEpisodes(t, ctx, pool, "2026-06-10")
	if strings.Join(after, ",") != strings.Join(before, ",") {
		t.Fatalf("saved night changed: before=%v after=%v", before, after)
	}
}

func TestIngestEpochPeriodDroppedAndValidPeriodStored(t *testing.T) {
	ctx, db, pool := epochSleepFixture(t)
	body := sleepUpload(
		[]string{periodJSON("1970-01-01"), periodJSON("2026-06-10")},
		[]string{episodeJSON("1970-01-01"), episodeJSON("2026-06-10")})
	if err := processUpload(t, db, body); err != nil {
		t.Fatal(err)
	}
	if got := savedEpisodes(t, ctx, pool, "2026-06-10"); len(got) != 1 {
		t.Fatalf("valid episode not stored: %v", got)
	}
	var epoch int
	if err := pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM sleep_period_coverage WHERE wake_date < '2000') + (SELECT COUNT(*) FROM completed_sleep_episode WHERE wake_date < '2000')`).Scan(&epoch); err != nil || epoch != 0 {
		t.Fatalf("epoch sleep rows stored: %d err=%v", epoch, err)
	}
}
