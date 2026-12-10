package handler

import (
	"strings"
	"testing"
)

func TestParseMetricPayloadParsesBoundNightSleepCoverage(t *testing.T) {
	parsed, err := parseMetricPayload([]byte(`{
		"data": {
			"metrics": [{"name":"night_sleep_total","units":"hr","data":[{"date":"2026-09-10T07:00:00+02:00","source":"Apple Watch","qty":7.2}]}],
			"night_sleep_coverage": [{
				"wake_date":"2026-09-10","metric_date":"2026-09-10T07:00:00+02:00","source":"Apple Watch",
				"source_epoch":"initial","capture_completeness":"complete","sync_generation":"sync-42",
				"covered_interval_start":"2026-09-09T12:00:00+02:00","covered_interval_end":"2026-09-10T12:00:00+02:00"
			}]
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Points) != 1 || len(parsed.NightSleepCoverage) != 1 {
		t.Fatalf("parsed payload = %#v", parsed)
	}
	coverage := parsed.NightSleepCoverage[0]
	if coverage.InputHash == "" || !containsCommittedNightPoint(parsed.Points, coverage) {
		t.Fatalf("coverage was not tied to exact raw point: %#v", coverage)
	}
}

func TestParseMetricPayloadKeepsMetricsWhenCoverageIsUnbounded(t *testing.T) {
	parsed, err := parseMetricPayload([]byte(`{"data":{"metrics":[{"name":"step_count","units":"count","data":[{"date":"2026-09-10T07:00:00+02:00","source":"Apple Watch","qty":42}]}],"night_sleep_coverage":[{"wake_date":"2026-09-10","capture_completeness":"complete"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Points) != 1 || len(parsed.NightSleepCoverage) != 0 || len(parsed.NightSleepCoverageErr) != 1 {
		t.Fatalf("parsed payload = %#v", parsed)
	}
}

func TestParseMetricPayloadKeepsMetricsWhenCoverageDoesNotBind(t *testing.T) {
	parsed, err := parseMetricPayload([]byte(`{
		"data": {
			"metrics": [{"name":"night_sleep_total","units":"hr","data":[{"date":"2026-09-10T07:00:00+02:00","source":"Apple Watch","qty":7.2}]}],
			"night_sleep_coverage": [{
				"wake_date":"2026-09-10","metric_date":"2026-09-10T08:00:00+02:00","source":"Apple Watch",
				"source_epoch":"initial","capture_completeness":"complete","sync_generation":"sync-42",
				"covered_interval_start":"2026-09-09T12:00:00+02:00","covered_interval_end":"2026-09-10T12:00:00+02:00"
			}]
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Points) != 1 || len(parsed.NightSleepCoverage) != 0 || len(parsed.NightSleepCoverageErr) != 1 {
		t.Fatalf("parsed payload = %#v", parsed)
	}
}

func TestParseMetricPayloadBindsCompletedEpisodesToCompletePeriodCoverage(t *testing.T) {
	parsed, err := parseMetricPayload([]byte(`{
		"data": {
			"sleep_period_coverage": [{
				"wake_date":"2026-09-10","source_epoch":"health-sync-ios-v1","capture_completeness":"complete","sync_generation":"period-42",
				"covered_interval_start":"2026-09-09T10:00:00Z","covered_interval_end":"2026-09-10T10:00:00Z"
			}],
			"completed_sleep_episodes": [{
				"wake_date":"2026-09-10","start":"2026-09-09T22:00:00Z","end":"2026-09-10T06:00:00Z","source":"Apple Watch",
				"source_epoch":"health-sync-ios-v1","sync_generation":"period-42"
			}]
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.SleepPeriodCoverage) != 1 || len(parsed.CompletedSleepEpisodes["2026-09-10"]) != 1 {
		t.Fatalf("parsed period payload = %#v", parsed)
	}
	episode := parsed.CompletedSleepEpisodes["2026-09-10"][0]
	if episode.InputHash == "" || episode.EpisodeID == "" || episode.CoverageGeneration != "period-42" {
		t.Fatalf("episode did not receive server identity: %#v", episode)
	}
}

func TestParseMetricPayloadKeepsCompleteEmptySleepPeriod(t *testing.T) {
	parsed, err := parseMetricPayload([]byte(`{
		"data": {
			"metrics": [],
			"sleep_period_coverage": [{
				"wake_date":"2026-09-10","source_epoch":"health-sync-ios-v1","capture_completeness":"complete","sync_generation":"empty-period-42",
				"covered_interval_start":"2026-09-09T10:00:00Z","covered_interval_end":"2026-09-10T10:00:00Z"
			}],
			"completed_sleep_episodes": []
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Points) != 0 || len(parsed.SleepPeriodCoverage) != 1 {
		t.Fatalf("parsed empty period payload = %#v", parsed)
	}
	if episodes, found := parsed.CompletedSleepEpisodes["2026-09-10"]; found || len(episodes) != 0 {
		t.Fatalf("empty period unexpectedly has episodes: %#v", parsed.CompletedSleepEpisodes)
	}
}

func TestParseMetricPayloadKeepsMetricsWhenEpisodeDoesNotMatchCoverageGeneration(t *testing.T) {
	parsed, err := parseMetricPayload([]byte(`{
		"data": {
			"metrics": [{"name":"step_count","units":"count","data":[{"date":"2026-09-10T07:00:00Z","source":"Apple Watch","qty":42}]}],
			"sleep_period_coverage": [{
				"wake_date":"2026-09-10","source_epoch":"health-sync-ios-v1","capture_completeness":"complete","sync_generation":"period-42",
				"covered_interval_start":"2026-09-09T10:00:00Z","covered_interval_end":"2026-09-10T10:00:00Z"
			}],
			"completed_sleep_episodes": [{
				"wake_date":"2026-09-10","start":"2026-09-09T22:00:00Z","end":"2026-09-10T06:00:00Z","source":"Apple Watch",
				"source_epoch":"health-sync-ios-v1","sync_generation":"other-generation"
			}]
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Points) != 1 || len(parsed.SleepPeriodCoverage) != 0 || len(parsed.SleepPeriodCoverageErr) != 1 ||
		!strings.Contains(parsed.SleepPeriodCoverageErr[0].Error(), "does not match period coverage generation") {
		t.Fatalf("parsed payload = %#v", parsed)
	}
}

// A source that writes repeated sample layers makes the phone's night total
// several times the real night. The same source's episodes bound it, so the
// night binds with the covered hours instead of being dropped as impossible.
func TestParseMetricPayloadCapsInflatedNightTotalByEpisodes(t *testing.T) {
	body := func(qty string) []byte {
		return []byte(`{
		"data": {
			"metrics": [{"name":"night_sleep_total","units":"hr","data":[
				{"date":"2020-07-29 00:00:00 +0200","source":"Zepp Life","qty":` + qty + `},
				{"date":"2020-07-29 00:00:00 +0200","source":"Other","qty":20.2}]}],
			"night_sleep_coverage": [{
				"wake_date":"2020-07-29","metric_date":"2020-07-29 00:00:00 +0200","source":"Zepp Life",
				"source_epoch":"health-sync-ios-v1","capture_completeness":"complete","sync_generation":"n-1",
				"covered_interval_start":"2020-07-28T10:00:00Z","covered_interval_end":"2020-07-29T10:00:00Z"
			}],
			"sleep_period_coverage": [{
				"wake_date":"2020-07-29","source_epoch":"health-sync-ios-v1","capture_completeness":"complete","sync_generation":"p-1",
				"covered_interval_start":"2020-07-28T10:00:00Z","covered_interval_end":"2020-07-29T10:00:00Z"
			}],
			"completed_sleep_episodes": [
				{"wake_date":"2020-07-29","start":"2020-07-28T21:00:00Z","end":"2020-07-29T01:00:00Z","source":"Zepp Life","source_epoch":"health-sync-ios-v1","sync_generation":"p-1"},
				{"wake_date":"2020-07-29","start":"2020-07-29T00:30:00Z","end":"2020-07-29T04:30:00Z","source":"Zepp Life","source_epoch":"health-sync-ios-v1","sync_generation":"p-1"}
			]
		}
	}`)
	}
	parsed, err := parseMetricPayload(body("20.18"))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Points) != 1 || parsed.Points[0].Source != "Zepp Life" || parsed.Points[0].Qty != 7.5 {
		t.Fatalf("points = %#v, want only Zepp Life capped to 7.5 h (the other source has no episodes and stays impossible)", parsed.Points)
	}
	if len(parsed.NightSleepCoverage) != 1 {
		t.Fatalf("night coverage did not bind: %v", parsed.NightSleepCoverageErr)
	}
	// A total below the covered time (awake inside an episode) is kept.
	parsed, err = parseMetricPayload(body("6.9"))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Points) != 1 || parsed.Points[0].Qty != 6.9 {
		t.Fatalf("points = %#v, want 6.9 kept", parsed.Points)
	}
}
