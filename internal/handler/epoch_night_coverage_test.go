package handler

import (
	"fmt"
	"testing"
)

func nightCoverageUpload(wakeDate, metricDate string) string {
	return fmt.Sprintf(`{"data":{"metrics":[{"name":"sleep_total","units":"hr","data":[
		{"date":"2026-06-10 07:00:00 +0000","qty":7,"source":"Watch"}]}],
		"night_sleep_coverage":[{"wake_date":%q,"metric_date":%q,"source":"Watch","source_epoch":"e1",
		"capture_completeness":"complete","sync_generation":"g1",
		"covered_interval_start":"2026-06-09T12:00:00Z","covered_interval_end":"2026-06-10T12:00:00Z"}]}}`, wakeDate, metricDate)
}

// The parser and validators do not judge the date cutoff: the storage writers
// do, after validation. These payloads are therefore rejected exactly as they
// were before the cutoff existed.
func TestCutoffDoesNotChangeParserValidation(t *testing.T) {
	// A night coverage item that does not bind to a night_sleep_total point is
	// reported, whatever its dates are.
	for _, c := range [][2]string{
		{"2026-06-10", "1970-01-01junk"},
		{"1970-01-01", "1970-01-01junk"},
		{"1970-01-01", "1970-01-01 00:00:00 +0000"},
	} {
		body := []byte(nightCoverageUpload(c[0], c[1]))
		parsed, err := parseMetricPayload(body)
		if err != nil {
			t.Fatal(err)
		}
		if len(parsed.NightSleepCoverageErr) == 0 {
			t.Fatalf("%v: unbound coverage was not reported", c)
		}
		if validSleepRolloutLegacy(body) {
			t.Fatalf("%v: validSleepRolloutLegacy accepted an unbound coverage item", c)
		}
	}
	// A pre-cutoff step_count beside a modern sleep_total still fails the
	// sleep-only check.
	mixed := []byte(`{"data":{"metrics":[
		{"name":"sleep_total","units":"hr","data":[{"date":"2026-06-10 07:00:00 +0000","qty":7,"source":"Watch"}]},
		{"name":"step_count","units":"count","data":[{"date":"1970-01-01 00:00:00 +0000","qty":3,"source":"Watch"}]}]}}`)
	if validSleepRolloutLegacy(mixed) {
		t.Fatal("a non-sleep point must still make the legacy sleep packet invalid")
	}
}
