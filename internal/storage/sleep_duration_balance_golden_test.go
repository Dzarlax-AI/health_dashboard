package storage

import (
	"testing"
	"time"

	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

// The shared dbt balance SQL against results pinned from the former Go
// CalculateSleepDurationBalance (fixture sleep_balance_cases.json, generated
// once before the Go calculator was deleted). The overlap and duplicate-goal
// rejections of that calculator live in the storage validators
// (validateCompletedSleepEpisodeCommitments, validateSleepGoalsForStorage).
func TestSleepDurationBalanceSQLMatchesGolden(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	var cases []struct {
		Name  string
		Input struct {
			WakeDate string
			Zone     string
			Goals    []health.SleepGoal
			Coverage []health.SleepBalanceCoverage
			Episodes []health.CompletedSleepEpisode
		}
		Want health.SleepDurationBalance
	}
	goldenfix.Read(t, "sleep_balance_cases.json", &cases)
	if len(cases) == 0 {
		t.Fatal("empty fixture")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			loc, err := time.LoadLocation(c.Input.Zone)
			if err != nil {
				t.Fatal(err)
			}
			got, err := calculateSleepDurationBalanceSQL(t.Context(), db, c.Input.WakeDate, c.Input.Goals, c.Input.Coverage, c.Input.Episodes, loc)
			if err != nil {
				t.Fatal(err)
			}
			goldenfix.Check(t, c.Name, got, c.Want)
		})
	}
}

func TestSleepGoalsRejectDuplicateEffectiveDate(t *testing.T) {
	goals := []health.SleepGoal{
		{EffectiveDate: "2026-08-01", Hours: 8, Version: "manual-v1"},
		{EffectiveDate: "2026-08-01", Hours: 7.5, Version: "manual-v2"},
	}
	if err := validateSleepGoalsForStorage(goals); err == nil {
		t.Fatal("duplicate goal effective date was accepted")
	}
	if err := validateSleepGoalsForStorage(goals[:1]); err != nil {
		t.Fatal(err)
	}
}
