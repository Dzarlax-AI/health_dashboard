// Package onesource keeps the rule "each metric is computed in one place": it fails when a
// new file reads what the phone sent, or a former table, past the place that decides.
//
// If this test fails for your change, read the value from its owner instead:
//   - hours asleep, falling asleep, waking, naps, usual sleep: grid_sleep_days
//     (dailySleepSQL, withSleepDays, leadNightsSQL, usualSleepSQL);
//   - is the night over: over_at of grid_sleep_days (nightOpenSQL);
//   - night heart rate, HRV, breathing, SpO2, wrist temperature: the device nights
//     (device_night_reader.go, device_vitals.go);
//   - one value of a day: day_values.go, daily_source_value, preferredSumSQL;
//   - readiness: grid_daily_readiness.display_score.
//
// Add a file to a list only when it writes the raw record or decides from it.
package onesource

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type rule struct {
	name    string
	pattern *regexp.Regexp
	allowed map[string]string // file -> why it may
}

const (
	offline = "offline profile graph, no reader in the product"
	schema  = "names of tables and columns"
	writer  = "writes the record of the phone"
	decides = "the place that decides"
)

var rules = []rule{
	{"the night record of the phone", regexp.MustCompile(`(?i)\b(from|join|update|into)\s+completed_night_sleep\b|["(']completed_night_sleep["')]`), map[string]string{
		"experiments/dbt_metrics/briefing_night_ranges.sql":                        "live night values until the device nights are computed",
		"experiments/dbt_metrics/models/archived_main_night_v1.sql":                offline,
		"experiments/dbt_metrics/models/native_night_calendar_v1.sql":              offline,
		"experiments/dbt_metrics/models/native_sleep_interval_v1.sql":              offline,
		"experiments/dbt_metrics/models/readiness_night_vitals_v1.sql":             "live night values until the device nights are computed",
		"experiments/dbt_metrics/models/semantic_hrv_night_v1.sql":                 offline,
		"experiments/dbt_metrics/models/semantic_sleep_continuity_v1.sql":          offline,
		"experiments/dbt_metrics/models/semantic_sleep_day_v1.sql":                 offline,
		"experiments/dbt_metrics/models/semantic_sleep_duration_cache_v1.sql":      offline,
		"experiments/dbt_metrics/models/semantic_sleep_duration_comparison_v1.sql": offline,
		"experiments/dbt_metrics/models/semantic_sleep_history_v1.sql":             offline,
		"experiments/dbt_metrics/models/semantic_sleep_intervals_v1.sql":           offline,
		"experiments/dbt_metrics/models/semantic_sleep_quality_v1.sql":             offline,
		"experiments/dbt_metrics/models/sleep_duration_reference_v1.sql":           offline,
		"experiments/dbt_metrics/readiness_night_vitals_live.go":                   "live night values until the device nights are computed",
		"internal/storage/cache_maintenance_phases.go":                             "a date without any night keeps no score",
		"internal/storage/completed_night_sleep.go":                                writer,
		"internal/storage/device_night_reader.go":                                  "are the device nights computed for this range",
		"internal/storage/device_nights.go":                                        decides,
		"internal/storage/grid_nights.go":                                          "date of the first night and freshness of the stored row",
		"internal/storage/insight_night_series.go":                                 "live night values until the device nights are computed",
		"internal/storage/lead_nights.go":                                          decides,
		"internal/storage/night_sleep_ingest.go":                                   writer,
		"internal/storage/readiness_night.go":                                      "date of the last night, for a value shown without a score",
		"internal/storage/schema_contract.go":                                      schema,
		"internal/storage/schema_contract_columns.go":                              schema,
		"internal/storage/sleep_duration_balance.go":                               "writes the periods of the sleep balance",
		"internal/storage/sleep_duration_comparison.go":                            "installs the former view; the columns come from leadNightsSQL",
		"internal/storage/sleep_episode_study_diagnostic.go":                       "offline study, cmd/sleep_episode_study",
		"internal/storage/sleep_rollout_publication.go":                            schema,
	}},
	{"the phone's mark of a finished night", regexp.MustCompile(`capture_completeness|claim_eligibility`), map[string]string{
		"experiments/dbt_metrics/briefing_night_ranges.sql":                        "live night values until the device nights are computed",
		"experiments/dbt_metrics/macros/completed_night_sleep_v1.sql":              writer,
		"experiments/dbt_metrics/macros/insight_patterns_v1.sql":                   "the columns come from leadNightsSQL",
		"experiments/dbt_metrics/macros/insight_sleep_stages.sql":                  "the columns come from leadNightsSQL",
		"experiments/dbt_metrics/macros/readiness_night_vitals_v1.sql":             "live night values until the device nights are computed",
		"experiments/dbt_metrics/macros/sleep_duration_comparison_fields.sql":      offline,
		"experiments/dbt_metrics/macros/sleep_duration_reference_v1.sql":           offline,
		"experiments/dbt_metrics/models/native_sleep_interval_v1.sql":              offline,
		"experiments/dbt_metrics/models/semantic_sleep_continuity_v1.sql":          offline,
		"experiments/dbt_metrics/models/semantic_sleep_day_v1.sql":                 offline,
		"experiments/dbt_metrics/models/semantic_sleep_duration_cache_v1.sql":      offline,
		"experiments/dbt_metrics/models/semantic_sleep_duration_comparison_v1.sql": offline,
		"experiments/dbt_metrics/models/semantic_sleep_history_v1.sql":             offline,
		"experiments/dbt_metrics/models/semantic_sleep_night_card_v1.sql":          offline,
		"experiments/dbt_metrics/models/semantic_sleep_quality_v1.sql":             offline,
		"internal/handler/health.go":                                               "receives the record of the phone",
		"internal/storage/completed_night_sleep.go":                                writer,
		"internal/storage/device_nights.go":                                        decides,
		"internal/storage/grid_nights.go":                                          "date of the first night and freshness of the stored row",
		"internal/storage/insight_night_series.go":                                 "live night values until the device nights are computed",
		"internal/storage/lead_nights.go":                                          decides,
		"internal/storage/morning_sleep_reference.go":                              "the columns come from leadNightsSQL",
		"internal/storage/night_sleep_ingest.go":                                   writer,
		"internal/storage/schema_contract_columns.go":                              schema,
		"internal/storage/sleep_duration_balance.go":                               "writes the periods of the sleep balance",
		"internal/storage/sleep_duration_comparison.go":                            "installs the former view; the columns come from leadNightsSQL",
		"internal/storage/sleep_episode_study.go":                                  "offline study, cmd/sleep_episode_study",
		"internal/storage/sleep_episode_study_diagnostic.go":                       "offline study, cmd/sleep_episode_study",
	}},
	{"the raw total of a night", regexp.MustCompile(`["']night_sleep_total["']`), map[string]string{
		"cmd/seed_review_tenant/main.go":                               "writes the demo profile",
		"experiments/dbt_metrics/macros/metric_lists.sql":              schema,
		"experiments/dbt_metrics/macros/briefing_metric_trends.sql":    "names the series it was given",
		"experiments/dbt_metrics/models/briefing_metric_trends_v1.sql": offline,
		"internal/handler/health.go":                                   "receives the record of the phone",
		"internal/handler/stand_worker.go":                             "offline test stand",
		"internal/health/aligned_daily.go":                             "names the series it was given",
		"internal/health/quality.go":                                   "possible values of a received record",
		"internal/health/scoring.go":                                   "names the series it was given",
		"internal/sleepshadow/server.go":                               offline,
		"internal/storage/briefing.go":                                 "replaced by the sleep days where they have a row",
		"internal/storage/completed_night_sleep.go":                    writer,
		"internal/storage/grid_inputs.go":                              "replaced by the sleep days where they have a row",
		"internal/storage/grid_points_batch.go":                        "replaced by the sleep days where they have a row",
		"internal/storage/night_sleep_ingest.go":                       writer,
		"internal/storage/schema_contract_columns.go":                  schema,
		"internal/storage/sleep_days.go":                               decides,
		"internal/storage/sleep_episode_study_diagnostic.go":           "offline study, cmd/sleep_episode_study",
		"internal/storage/sleep_source_preference.go":                  "list of the devices to choose from",
		"internal/storage/today_briefing_capture.go":                   "names of the captured series",
	}},
	{"the former view of the usual sleep", regexp.MustCompile(`(?i)\b(from|join)\s+sleep_duration_reference_v1\b|SelectMorningReportSleep\(`), map[string]string{
		"experiments/dbt_metrics/runtimefields/main.go": offline,
		"internal/health/morning_report_sleep.go":       "defines it for the offline comparison",
	}},
	{"sleep hours past grid_sleep_days", regexp.MustCompile(`(?is)select[^;` + "`" + `]{0,300}\bsleep_(total|deep|rem|core|awake)\b[^;` + "`" + `]{0,300}\bfrom\s+daily_scores\b`), map[string]string{
		"cmd/readiness_sleep_capture_probe/main.go": "offline probe",
		"internal/storage/sleep_episode_study.go":   "offline study, cmd/sleep_episode_study",
		"internal/storage/stress_validation.go":     "offline validation; the hours come from dailySleepSQL",
	}},
	{"readiness past the readiness layer", regexp.MustCompile(`(?is)select[^;` + "`" + `]{0,200}\breadiness\b[^;` + "`" + `]{0,200}\bfrom\s+daily_scores\b`), map[string]string{}},
}

func TestRawRecordsAreReadOnlyByTheirOwners(t *testing.T) {
	root := filepath.Join("..", "..")
	used := make([]map[string]bool, len(rules))
	for i := range used {
		used[i] = map[string]bool{}
	}
	for _, dir := range []string{"internal", "cmd", "experiments/dbt_metrics"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				switch rel {
				case "experiments/dbt_metrics/tests", "experiments/dbt_metrics/fixtures", "experiments/dbt_metrics/semantic",
					"experiments/dbt_metrics/scripts", "experiments/dbt_metrics/target", "experiments/dbt_metrics/dbt_packages":
					return fs.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(rel, "_test.go") || !strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, ".sql") {
				return nil
			}
			text, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for i, r := range rules {
				where := r.pattern.FindIndex(text)
				if where == nil {
					continue
				}
				used[i][rel] = true
				if r.allowed[rel] == "" {
					t.Errorf("%s:%d reads %s; take the value from its owner (see the package comment)", rel, 1+strings.Count(string(text[:where[0]]), "\n"), r.name)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i, r := range rules {
		for file := range r.allowed {
			if !used[i][file] {
				t.Errorf("%s no longer reads %s: remove it from the list", file, r.name)
			}
		}
	}
}
