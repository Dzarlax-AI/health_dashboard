package storage

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// storeUsualSleep stores the usual duration of every saved night by the rule itself. The
// rows are older than the nights, so the readers keep the state of the saved night.
func storeUsualSleep(t *testing.T, db *DB) {
	t.Helper()
	gridExec(t, db, `delete from grid_sleep_days`)
	gridExec(t, db, `insert into grid_sleep_days (date, source, night_hours, nap_hours, total_hours, provisional, rule_version, computed_at)
		select wake_date, source, case when capture_completeness = 'complete' then duration_hours end, 0, duration_hours, false, 1, '2000-01-01' from completed_night_sleep`)
	gridExec(t, db, `update grid_sleep_days g set usual_hours = n.usual_hours, over_at = n.over_at from (`+
		dbtmetrics.NightStateSQL("(select date, source, night_hours, computed_at as wake_at from grid_sleep_days)", "grid_sleep_days", "metric_points", "'0001-01-01'", "'9999-01-01'", "'UTC'")+`) n where n.date = g.date`)
}

func TestSleepDurationComparisonSnapshots(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	t.Run("catalog window and minimum", func(t *testing.T) { checkSleepReferenceContract(t, db) })
	ctx := t.Context()
	date, _ := time.Parse(time.DateOnly, "2026-10-26")
	wake := date.Format(time.DateOnly)
	if comparison := db.GetSleepDurationComparison(ctx, wake); comparison != nil {
		t.Fatalf("default-off returned %+v", comparison)
	}
	if err := db.SaveSettings(map[string]string{sleepComparisonSetting: "true"}); err != nil {
		t.Fatal(err)
	}
	missing := db.GetSleepDurationComparison(ctx, wake)
	if missing.Status != health.SleepComparisonNoNight || missing.DurationMinutes != nil || missing.DeltaMinutes != nil {
		t.Fatalf("missing date reused another night: %+v", missing)
	}
	for i := range 13 {
		day := date.AddDate(0, 0, -i)
		if i == 2 || i == 8 {
			continue
		}
		night := health.CompletedNightSleep{
			WakeDate: day.Format(time.DateOnly), DurationHours: 7.5, Source: "Synthetic Watch",
			SourceEpoch: "sample", AlgorithmVersion: "v1", InputHash: day.Format(time.DateOnly),
			CaptureCompleteness: health.NightCaptureComplete, DurationAssessment: health.NightDurationPlausible,
			FinalizationState: health.NightFinalFinal, ClaimEligibility: health.NightClaimEligible, ObservedAt: day,
		}
		if i == 0 {
			night.DurationHours = 6.8
		}
		if i == 0 || i == 9 {
			night.CaptureCompleteness, night.FinalizationState, night.ClaimEligibility = health.NightCapturePartial, health.NightFinalProvisional, health.NightClaimIneligible
		}
		if err := db.SaveCompletedNightSleep(ctx, night, nil); err != nil {
			t.Fatal(err)
		}
	}
	storeUsualSleep(t, db)
	type chartRow struct {
		Scenario string `json:"scenario"`
		health.SleepDurationComparison
	}
	var export []chartRow
	collect := func(scenario string) {
		for i := 9; i >= 0; i-- {
			f := db.GetSleepDurationComparison(ctx, date.AddDate(0, 0, -i).Format(time.DateOnly))
			export = append(export, chartRow{Scenario: scenario, SleepDurationComparison: *f})
		}
	}
	if err := db.SaveSettings(map[string]string{PreferredSleepSourceSetting: "Later choice"}); err != nil {
		t.Fatal(err)
	}
	six := db.GetSleepDurationComparison(ctx, wake)
	if six.SourceSelectionReason != "" || six.PreferredSleepSource != "" {
		t.Fatalf("an old night adopted the current preference: %+v", six)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE completed_night_sleep SET diagnostics='{"source_selection_reason":"preferred_unavailable","preferred_sleep_source":"Earlier choice"}' WHERE wake_date=$1`, wake); err != nil {
		t.Fatal(err)
	}
	explained := db.GetSleepDurationComparison(ctx, wake)
	if explained.Source != "Synthetic Watch" || explained.PreferredSleepSource != "Earlier choice" || explained.SourceSelectionReason != "preferred_unavailable" || explained.FactVersion == six.FactVersion {
		t.Fatalf("snapshot explanation: %+v", explained)
	}

	if six.Status != health.SleepComparisonInsufficient || *six.EligibleNights != 9 || six.DeltaMinutes != nil {
		t.Fatalf("threshold: %+v", six)
	}
	collect("Nine comparable nights")
	oldest := date.AddDate(0, 0, -9).Format(time.DateOnly)
	if _, err := db.pool.Exec(ctx, `UPDATE completed_night_sleep SET capture_completeness='complete' WHERE wake_date=$1`, oldest); err != nil {
		t.Fatal(err)
	}
	storeUsualSleep(t, db)
	started := time.Now()
	first := db.GetSleepDurationComparison(ctx, wake)
	t.Logf("enabled comparison read including tenant setting: %s", time.Since(started))
	if first.Status != health.SleepComparisonAvailable || *first.EligibleNights != 10 || *first.DurationMinutes != 408 ||
		*first.ReferenceMinutes != 450 || *first.DeltaMinutes != -42 || first.WindowStart != "2026-09-28" || first.WindowEndExclusive != wake ||
		first.Finalization != health.NightFinalProvisional || first.FactVersion == six.FactVersion {
		t.Fatalf("common fact: %+v", first)
	}
	collect("Ten comparable nights")
	if _, err := db.pool.Exec(ctx, "UPDATE completed_night_sleep SET duration_hours=8.5 WHERE wake_date=$1", oldest); err != nil {
		t.Fatal(err)
	}
	storeUsualSleep(t, db)
	revised := db.GetSleepDurationComparison(ctx, wake)
	// One corrected night out of ten moves the fact (history_version) but not the median reference (rule v2):
	// nine nights of 7.5 h and one of 8.5 h keep the reference at 7.5 h (the v1 mean gave 7.64 h and -51 min).
	if *revised.DeltaMinutes != -42 || *revised.ReferenceMinutes != 450 || revised.FactVersion == first.FactVersion {
		t.Fatalf("historical correction did not change the fact: %+v", revised)
	}
	collect("Late correction")
	if output := os.Getenv("SLEEP_REFERENCE_CHART_EXPORT"); output != "" {
		body, err := json.MarshalIndent(export, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(output, append(body, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// The comparison does not read the view, so losing it changes nothing for the
	// reader. Verify the migrator can restore it and the runtime rejects a
	// drifted definition.
	if _, err := db.pool.Exec(ctx, "ALTER VIEW sleep_duration_reference_v1 RENAME TO broken_sleep_duration_reference"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.pool.Exec(ctx, "DROP VIEW broken_sleep_duration_reference"); err != nil {
			t.Error(err)
		}
		if err := db.MigrateSchemaContractContext(ctx); err != nil {
			t.Error(err)
		}
	}()
	if fact := db.GetSleepDurationComparison(ctx, wake); fact.Status == health.SleepComparisonUnavailable {
		t.Fatalf("missing view: %+v", fact)
	}
	// A failed read degrades only the comparison.
	stopped, stop := context.WithCancel(ctx)
	stop()
	if unavailable := db.GetSleepDurationComparison(stopped, wake); unavailable.Status != health.SleepComparisonUnavailable || unavailable.DeltaMinutes != nil {
		t.Fatalf("failed read: %+v", unavailable)
	}
	if err := db.VerifySchemaContractContext(ctx); err == nil {
		t.Fatal("schema contract accepted a missing view")
	}
}

// The catalog uses JSON-compatible YAML, like the embedded HealthKit ingress contract.
func checkSleepReferenceContract(t *testing.T, db *DB) {
	t.Helper()
	catalog, err := os.ReadFile("../../experiments/dbt_metrics/models/health_metric_catalog.yml")
	if err != nil {
		t.Fatal(err)
	}
	type rule struct {
		WindowDays    int `json:"window_days"`
		MinimumNights int `json:"minimum_nights"`
	}
	var document struct {
		Models []struct {
			Config struct {
				Meta struct {
					Catalog struct {
						Bindings map[string]rule `json:"dbt_bindings"`
					} `json:"health_catalog"`
				}
			}
		}
	}
	if err := json.Unmarshal(catalog, &document); err != nil {
		t.Fatal(err)
	}
	var spec rule
	for _, model := range document.Models {
		if binding, ok := model.Config.Meta.Catalog.Bindings["sleep_duration_reference_v1"]; ok {
			spec = binding
			break
		}
	}
	if spec.MinimumNights < 2 || spec.WindowDays < spec.MinimumNights {
		t.Fatalf("invalid sleep reference binding: %+v", spec)
	}

	// The target and the night just before the window must never contribute.
	ctx := t.Context()
	target := time.Date(2015, 7, 1, 0, 0, 0, 0, time.UTC)
	wake := target.Format(time.DateOnly)
	save := func(daysAgo int, hours float64) {
		t.Helper()
		day := target.AddDate(0, 0, -daysAgo)
		night := health.CompletedNightSleep{
			WakeDate: day.Format(time.DateOnly), DurationHours: hours, Source: "synthetic",
			SourceEpoch: "contract", AlgorithmVersion: "v1", InputHash: day.Format(time.DateOnly),
			CaptureCompleteness: health.NightCaptureComplete, DurationAssessment: health.NightDurationPlausible,
			FinalizationState: health.NightFinalFinal, ClaimEligibility: health.NightClaimEligible, ObservedAt: day,
		}
		if err := db.SaveCompletedNightSleep(ctx, night, nil); err != nil {
			t.Fatal(err)
		}
	}
	save(0, 6)
	save(spec.WindowDays+1, 10)
	for i := 1; i < spec.MinimumNights; i++ {
		save(i, 8)
	}
	check := func(expected int, available bool) {
		t.Helper()
		var start, end string
		var count int
		var mean *float64
		err := db.pool.QueryRow(ctx, `SELECT window_start,window_end_exclusive,eligible_nights,reference_hours
			FROM sleep_duration_reference_v1 WHERE wake_date=$1`, wake).Scan(&start, &end, &count, &mean)
		if err != nil {
			t.Fatal(err)
		}
		if start != target.AddDate(0, 0, -spec.WindowDays).Format(time.DateOnly) || end != wake ||
			count != expected || (mean != nil) != available || (mean != nil && *mean != 8) {
			t.Fatalf("catalog %+v: got [%s,%s), count=%d, mean=%v; want count=%d, available=%t", spec, start, end, count, mean, expected, available)
		}
	}
	check(spec.MinimumNights-1, false)
	save(spec.WindowDays, 8)
	check(spec.MinimumNights, true)
}

// Science audit stage 7, sleep #27: the reference is the median of the eligible nights (rule
// sleep_duration_reference_v2), so one short or partial night does not pull the usual duration down.
func TestSleepDurationReferenceIsTheMedian(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	target := time.Date(2015, 9, 1, 0, 0, 0, 0, time.UTC)
	wake := target.Format(time.DateOnly)
	hours := []float64{7.5, 7.0, 8.0, 7.5, 3.0, 7.75, 7.25, 7.5} // one 3 h night among ordinary ones
	for i, h := range hours {
		day := target.AddDate(0, 0, -(i + 1))
		night := health.CompletedNightSleep{
			WakeDate: day.Format(time.DateOnly), DurationHours: h, Source: "synthetic",
			SourceEpoch: "contract", AlgorithmVersion: "v1", InputHash: day.Format(time.DateOnly),
			CaptureCompleteness: health.NightCaptureComplete, DurationAssessment: health.NightDurationPlausible,
			FinalizationState: health.NightFinalFinal, ClaimEligibility: health.NightClaimEligible, ObservedAt: day,
		}
		if err := db.SaveCompletedNightSleep(ctx, night, nil); err != nil {
			t.Fatal(err)
		}
	}
	tonight := health.CompletedNightSleep{
		WakeDate: wake, DurationHours: 7, Source: "synthetic", SourceEpoch: "contract", AlgorithmVersion: "v1", InputHash: wake,
		CaptureCompleteness: health.NightCaptureComplete, DurationAssessment: health.NightDurationPlausible,
		FinalizationState: health.NightFinalFinal, ClaimEligibility: health.NightClaimEligible, ObservedAt: target,
	}
	if err := db.SaveCompletedNightSleep(ctx, tonight, nil); err != nil {
		t.Fatal(err)
	}
	var reference float64
	var count int
	var rule string
	if err := db.pool.QueryRow(ctx, `SELECT reference_hours,eligible_nights,rule_version FROM sleep_duration_reference_v1
		WHERE wake_date=$1`, wake).Scan(&reference, &count, &rule); err != nil {
		t.Fatal(err)
	}
	// Sorted: 3, 7, 7.25, 7.5, 7.5, 7.5, 7.75, 8 -> median 7.5; the mean would be 7.0625.
	if count != len(hours) || reference != 7.5 || rule != "sleep_duration_reference_v2" {
		t.Fatalf("reference %v over %d nights, rule %q; want the median 7.5 over %d nights, rule v2", reference, count, rule, len(hours))
	}
}
