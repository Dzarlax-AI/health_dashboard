package handler

import (
	"strings"
	"testing"
)

// The epoch episode carries the current period's generation but not the epoch
// period's: wake date alone must not make it "belong" to the dropped period.
func epochBindingMismatchUpload() string {
	return sleepUpload(
		[]string{periodJSONGen("1970-01-01", "gOld"), periodJSON("2026-06-10")},
		[]string{episodeJSONGen("1970-01-01", "g1")})
}

func TestParseMetricPayloadKeepsEpochEpisodeThatDoesNotBindToDroppedPeriod(t *testing.T) {
	parsed, err := parseMetricPayload([]byte(epochBindingMismatchUpload()))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.SleepPeriodCoverageErr) == 0 {
		t.Fatal("unbound epoch episode was dropped silently")
	}
	if len(parsed.SleepPeriodCoverage) != 0 {
		t.Fatalf("valid period accepted beside a rejected episode: %+v", parsed.SleepPeriodCoverage)
	}
}

// An upload carrying only an epoch period and its episodes is skipped by the
// storage writer and must not touch another night's saved episodes.
func TestIngestEpochPeriodOnlyKeepsSavedNight(t *testing.T) {
	ctx, db, pool := epochSleepFixture(t)
	good := sleepUpload([]string{periodJSON("2026-06-10")}, []string{episodeJSON("2026-06-10")})
	if err := processUpload(t, db, good); err != nil {
		t.Fatal(err)
	}
	before := savedEpisodes(t, ctx, pool, "2026-06-10")
	if len(before) != 1 {
		t.Fatalf("seeded episodes = %v, want 1", before)
	}
	epoch := sleepUpload([]string{periodJSON("1970-01-01")}, []string{episodeJSON("1970-01-01")})
	if err := processUpload(t, db, epoch); err != nil {
		t.Fatalf("upload must be accepted: %v", err)
	}
	if after := savedEpisodes(t, ctx, pool, "2026-06-10"); strings.Join(after, ",") != strings.Join(before, ",") {
		t.Fatalf("saved night changed: before=%v after=%v", before, after)
	}
	var stored int
	if err := pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM sleep_period_coverage WHERE wake_date < '2000') + (SELECT COUNT(*) FROM completed_sleep_episode WHERE wake_date < '2000')`).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("epoch sleep rows stored: %d err=%v", stored, err)
	}
}

func TestIngestEpochEpisodeMismatchKeepsSavedNight(t *testing.T) {
	ctx, db, pool := epochSleepFixture(t)
	good := sleepUpload([]string{periodJSON("2026-06-10")}, []string{episodeJSON("2026-06-10")})
	if err := processUpload(t, db, good); err != nil {
		t.Fatal(err)
	}
	before := savedEpisodes(t, ctx, pool, "2026-06-10")
	if len(before) != 1 {
		t.Fatalf("seeded episodes = %v, want 1", before)
	}

	// Rejected as a sleep-period block; the saved night must not change.
	if err := processUpload(t, db, epochBindingMismatchUpload()); err != nil {
		t.Fatalf("upload must still be accepted: %v", err)
	}
	after := savedEpisodes(t, ctx, pool, "2026-06-10")
	if strings.Join(after, ",") != strings.Join(before, ",") {
		t.Fatalf("saved night changed: before=%v after=%v", before, after)
	}
	var epoch int
	if err := pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM sleep_period_coverage WHERE wake_date < '2000') + (SELECT COUNT(*) FROM completed_sleep_episode WHERE wake_date < '2000')`).Scan(&epoch); err != nil || epoch != 0 {
		t.Fatalf("epoch sleep rows stored: %d err=%v", epoch, err)
	}
}
