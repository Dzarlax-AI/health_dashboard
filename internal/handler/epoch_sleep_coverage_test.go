package handler

import "testing"

func TestParseMetricPayloadDropsEpochSleepCoverageKeepsValid(t *testing.T) {
	period := func(wake string) string {
		return `{"wake_date":"` + wake + `","source_epoch":"e1","capture_completeness":"complete","sync_generation":"g1",` +
			`"covered_interval_start":"` + wake + `T00:00:00Z","covered_interval_end":"` + wake + `T23:00:00Z"}`
	}
	episode := func(wake string) string {
		return `{"wake_date":"` + wake + `","source":"Watch","source_epoch":"e1","sync_generation":"g1",` +
			`"start":"` + wake + `T01:00:00Z","end":"` + wake + `T07:00:00Z"}`
	}
	body := `{"data":{"metrics":[],"sleep_period_coverage":[` + period("1970-01-01") + `,` + period("2026-06-10") + `],` +
		`"completed_sleep_episodes":[` + episode("1970-01-01") + `,` + episode("2026-06-10") + `]}}`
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
