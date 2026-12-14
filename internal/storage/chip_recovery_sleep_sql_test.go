package storage

import (
	"context"
	"encoding/json"
	"maps"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func TestChipDBTRecoverySleepFeatures(t *testing.T) {
	db := chipDB(t)
	ctx := context.Background()
	anchor := time.Date(2026, 5, 7, 0, 0, 0, 0, time.UTC)
	date := anchor.Format(isoDate)
	for _, scenario := range []string{"all_missing", "mixed", "epoch", "surplus"} {
		t.Run(scenario, func(t *testing.T) {
			rows := map[string]health.SleepRow{}
			efficiencies := map[string]health.SleepEfficiencyResult{}
			captures := map[string]health.SleepCaptureConfidenceResult{}
			for offset := -8; offset <= 1; offset++ {
				if scenario == "all_missing" || (scenario == "mixed" && offset == -3) {
					continue
				}
				day := anchor.AddDate(0, 0, offset).Format(isoDate)
				total := 8.25
				if scenario != "surplus" && offset == -2 {
					total = 2.5
				}
				row := health.SleepRow{Date: day, Total: &total, Core: ptrFloat(5), Awake: ptrFloat(.25)}
				rows[day] = row
				efficiencies[day] = health.ComputeSleepEfficiency(row)
				captures[day] = health.ComputeSleepCaptureConfidence(row)
			}
			epochStart := ""
			if scenario == "epoch" {
				epochStart = anchor.AddDate(0, 0, -2).Format(isoDate)
			}
			cache := &sourceEpochRunCache{byDate: map[string]sourceEpochResolution{date: {epochID: "captured-epoch", startDate: epochStart}}}
			if err := db.writeRecoveryStabilityRow(ctx, anchor, date, cache, rows, efficiencies, captures, SleepArchitectureFeatureFields{}, date); err != nil {
				t.Fatal(err)
			}
			var actual recoveryFeatures
			var savedEpoch string
			if err := db.pool.QueryRow(ctx, "select features,source_epoch from feature_snapshots where date=$1 and sub_score=$2", date, SubScoreRecoveryStability).Scan(&actual, &savedEpoch); err != nil {
				t.Fatal(err)
			}
			if savedEpoch != "captured-epoch" {
				t.Fatalf("source epoch %q", savedEpoch)
			}
			expected := recoveryFeatureContext(anchor, epochStart, rows, efficiencies, captures, SleepArchitectureFeatureFields{})
			// 7 h default goal over known nights (>=3.0 h); the 2.5 h night is unknown.
			wantDebt := map[string]*float64{"all_missing": nil, "mixed": ptrFloat(-6.25), "epoch": nil, "surplus": ptrFloat(-8.75)}[scenario]
			if !chipValueEqual(actual.SleepDebt7dHours, wantDebt) {
				t.Fatalf("weekly debt: got %v, want %v hours", actual.SleepDebt7dHours, wantDebt)
			}
			payload, err := json.Marshal(recoverySleepDays(anchor, rows, efficiencies, captures, nil))
			if err != nil {
				t.Fatal(err)
			}
			chipExec(t, db, "insert into source_data.chip_recovery_sleep_input values ($1,$2::text::date,nullif($3,'')::date,$4)", scenario, date, epochStart, json.RawMessage(payload))
			var model recoveryFeatures
			if err := db.pool.QueryRow(ctx, "select debt_hours,mean_confidence,low_days,class_counts from dbt_output.chip_recovery_sleep_v1 where case_id=$1", scenario).Scan(&model.SleepDebt7dHours, &model.SleepCaptureMeanConfidence7d, &model.SleepCaptureLowDays7d, &model.SleepCaptureClassCounts7d); err != nil {
				t.Fatal(err)
			}
			for _, got := range []recoveryFeatures{actual, model} {
				if !chipValueEqual(got.SleepDebt7dHours, expected.SleepDebt7dHours) || !chipValueEqual(got.SleepCaptureMeanConfidence7d, expected.SleepCaptureMeanConfidence7d) || got.SleepCaptureLowDays7d != expected.SleepCaptureLowDays7d || !maps.Equal(got.SleepCaptureClassCounts7d, expected.SleepCaptureClassCounts7d) {
					t.Fatalf("weekly feature mismatch: got %+v, want %+v", got, expected)
				}
			}
		})
	}
	chipExec(t, db, `insert into source_data.chip_recovery_sleep_input values ('unknown',current_date,null,null),('incomplete',current_date,null,'[]')`)
	var n int
	if err := db.pool.QueryRow(ctx, `select count(*) from dbt_output.chip_recovery_sleep_v1 where case_id in ('unknown','incomplete')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("unavailable capture produced %d results: %v", n, err)
	}
}

// TestRecoverySleepDebtKnownNightsRule runs the chip macro directly (no dbt
// build needed): debt is sum(goal - hours) over nights with a known plausible
// duration, coarse nights included, NULL below three known nights of seven.
func TestRecoverySleepDebtKnownNightsRule(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	anchor := time.Date(2026, 5, 7, 0, 0, 0, 0, time.UTC)
	date := anchor.Format(isoDate)
	build := func(hours map[int]float64, coarse bool) []recoverySleepDay {
		rows := map[string]health.SleepRow{}
		eff := map[string]health.SleepEfficiencyResult{}
		captures := map[string]health.SleepCaptureConfidenceResult{}
		for back := 0; back < 7; back++ {
			day := anchor.AddDate(0, 0, -back).Format(isoDate)
			total, ok := hours[back]
			if !ok {
				continue
			}
			row := health.SleepRow{Date: day, Total: &total, Core: ptrFloat(total)}
			if coarse {
				row = health.SleepRow{Date: day, Total: &total, Unspecified: ptrFloat(total)}
			}
			rows[day], eff[day], captures[day] = row, health.ComputeSleepEfficiency(row), health.ComputeSleepCaptureConfidence(row)
		}
		return recoverySleepDays(anchor, rows, eff, captures, nil)
	}
	debt := func(days []recoverySleepDay, goal *float64) *float64 {
		for i := range days {
			days[i].GoalHours = goal
		}
		payload, _ := json.Marshal(days)
		var got, mean *float64
		var counts map[string]int
		if err := db.pool.QueryRow(t.Context(), recoverySleepFeaturesSQL, date, "", json.RawMessage(payload)).Scan(&got, &mean, new(int), &counts); err != nil {
			t.Fatal(err)
		}
		if (mean == nil) != days[0].ClassOnly || len(counts) == 0 {
			t.Fatal("unexpected capture class summary")
		}
		return got
	}
	legacy := make([]recoverySleepDay, 7)
	for i := range legacy {
		legacy[i] = recoverySleepDay{Day: anchor.AddDate(0, 0, -i).Format(isoDate), Class: "legacy", Confidence: 0.5}
	}
	debt(legacy, nil)
	for _, tc := range []struct {
		name   string
		hours  map[int]float64
		coarse bool
		goal   *float64
		want   *float64
	}{
		{"two known nights give no value", map[int]float64{0: 5, 1: 5}, false, nil, nil},
		{"three known nights", map[int]float64{0: 6, 3: 6, 5: 8}, false, nil, ptrFloat(21 - 20)},
		{"gap nights never add debt", map[int]float64{0: 7, 1: 7, 2: 7, 4: 7}, false, nil, ptrFloat(0)},
		{"coarse nights without stages count", map[int]float64{0: 7, 1: 6, 2: 8}, true, nil, ptrFloat(0)},
		{"manual goal", map[int]float64{0: 7, 1: 7, 2: 7}, false, ptrFloat(8), ptrFloat(3)},
		{"implausibly short night is unknown", map[int]float64{0: 2.5, 1: 7, 2: 7}, false, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := debt(build(tc.hours, tc.coarse), tc.goal); !chipValueEqual(got, tc.want) {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}
