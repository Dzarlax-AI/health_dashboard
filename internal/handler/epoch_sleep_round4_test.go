package handler

import (
	"fmt"
	"strings"
	"testing"
)

func rawPeriod(wake, epoch, generation string) string {
	return fmt.Sprintf(`{"wake_date":%q,"source_epoch":%q,"capture_completeness":"complete","sync_generation":%q,"covered_interval_start":"2026-06-09T12:00:00Z","covered_interval_end":"2026-06-10T12:00:00Z"}`,
		wake, epoch, generation)
}

// A malformed wake date is not judged as pre-cutoff: it must reach validation
// and reject the block instead of being dropped beside a valid period.
func TestMalformedSleepWakeDateIsRejectedNotDropped(t *testing.T) {
	for _, bad := range []string{"1bad-input", "1999-02-30", "1970-01-01junk"} {
		body := sleepUpload([]string{rawPeriod(bad, "e1", "g1"), periodJSON("2026-06-10")}, []string{episodeJSON("2026-06-10")})
		parsed, err := parseMetricPayload([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if len(parsed.SleepPeriodCoverageErr) == 0 || len(parsed.SleepPeriodCoverage) != 0 {
			t.Fatalf("%s: block not rejected: errs=%v coverage=%+v", bad, parsed.SleepPeriodCoverageErr, parsed.SleepPeriodCoverage)
		}
	}
}

func TestIngestMalformedSleepWakeDateKeepsSavedNight(t *testing.T) {
	ctx, db, pool := epochSleepFixture(t)
	good := sleepUpload([]string{periodJSON("2026-06-10")}, []string{episodeJSON("2026-06-10")})
	if err := processUpload(t, db, good); err != nil {
		t.Fatal(err)
	}
	before := savedEpisodes(t, ctx, pool, "2026-06-10")
	if len(before) != 1 {
		t.Fatalf("seeded episodes = %v, want 1", before)
	}
	// The valid complete period carries no episodes; a malformed period used to
	// be dropped, which turned the block into "complete with zero episodes".
	for _, malformed := range []string{"1bad-input", "1970-01-01junk"} {
		bad := sleepUpload([]string{rawPeriod(malformed, "e1", "g1"), periodJSON("2026-06-10")}, nil)
		if err := processUpload(t, db, bad); err != nil {
			t.Fatalf("%s: upload must still be accepted: %v", malformed, err)
		}
		after := savedEpisodes(t, ctx, pool, "2026-06-10")
		if strings.Join(after, ",") != strings.Join(before, ",") {
			t.Fatalf("%s: saved night changed: before=%v after=%v", malformed, before, after)
		}
	}
}

// Distinct (source_epoch, sync_generation) pairs must not collide through an
// embedded separator, which JSON allows inside client strings.
func TestEpochEpisodeBindingKeyDoesNotCollideOnSeparator(t *testing.T) {
	dropped := `{"wake_date":"1970-01-01","source_epoch":"a","capture_completeness":"complete","sync_generation":"b\u001fc","covered_interval_start":"1969-12-31T12:00:00Z","covered_interval_end":"1970-01-01T12:00:00Z"}`
	episode := `{"wake_date":"1970-01-01","source":"Watch","source_epoch":"a\u001fb","sync_generation":"c","start":"1970-01-01T01:00:00Z","end":"1970-01-01T05:00:00Z"}`
	body := sleepUpload([]string{dropped, periodJSON("2026-06-10")}, []string{episode})
	parsed, err := parseMetricPayload([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.SleepPeriodCoverageErr) == 0 || len(parsed.SleepPeriodCoverage) != 0 {
		t.Fatalf("colliding episode was dropped: errs=%v coverage=%+v", parsed.SleepPeriodCoverageErr, parsed.SleepPeriodCoverage)
	}
}
