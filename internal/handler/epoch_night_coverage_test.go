package handler

import (
	"fmt"
	"testing"
)

func nightCoverageUpload(metricDate string) string {
	return fmt.Sprintf(`{"data":{"metrics":[{"name":"sleep_total","units":"hr","data":[
		{"date":"2026-06-10 07:00:00 +0000","qty":7,"source":"Watch"}]}],
		"night_sleep_coverage":[{"wake_date":"2026-06-10","metric_date":%q,"source":"Watch","source_epoch":"e1",
		"capture_completeness":"complete","sync_generation":"g1",
		"covered_interval_start":"2026-06-09T12:00:00Z","covered_interval_end":"2026-06-10T12:00:00Z"}]}}`, metricDate)
}

// A night coverage item whose metric_date is malformed must reach binding
// validation and make the legacy rollout packet invalid, as it did before the
// cutoff existed. A well-formed pre-cutoff metric_date is dropped instead.
func TestMalformedNightCoverageMetricDateIsNotDropped(t *testing.T) {
	for _, bad := range []string{"1970-01-01junk", "1970-01-01 00:00:00 junk"} {
		parsed, err := parseMetricPayload([]byte(nightCoverageUpload(bad)))
		if err != nil {
			t.Fatal(err)
		}
		if len(parsed.NightSleepCoverageErr) == 0 {
			t.Fatalf("%q: malformed coverage was dropped, not reported", bad)
		}
		if validSleepRolloutLegacy([]byte(nightCoverageUpload(bad))) {
			t.Fatalf("%q: validSleepRolloutLegacy accepted a packet with an unbound coverage item", bad)
		}
	}
	epoch := nightCoverageUpload("1970-01-01 00:00:00 +0000")
	parsed, err := parseMetricPayload([]byte(epoch))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.NightSleepCoverage) != 0 || len(parsed.NightSleepCoverageErr) != 0 {
		t.Fatalf("well-formed epoch coverage must be dropped silently: %+v %v", parsed.NightSleepCoverage, parsed.NightSleepCoverageErr)
	}
}
