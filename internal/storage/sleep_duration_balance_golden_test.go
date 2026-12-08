package storage

import (
	"math"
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

// balanceFixture covers `measured` of the 14 periods ending 2026-09-11 (the
// newest first), each with one 7.5 h episode; the other periods have no
// coverage commitment at all.
func balanceFixture(t *testing.T, db *DB, measured []int, goals []health.SleepGoal) health.SleepDurationBalance {
	t.Helper()
	loc := time.UTC
	end := time.Date(2026, 9, 11, 0, 0, 0, 0, loc)
	var coverage []health.SleepBalanceCoverage
	var episodes []health.CompletedSleepEpisode
	for _, back := range measured {
		day := end.AddDate(0, 0, -back)
		wake := day.Format("2006-01-02")
		coverage = append(coverage, health.SleepBalanceCoverage{WakeDate: wake, CaptureState: health.SleepBalanceCoverageComplete, CoverageGeneration: "g"})
		start := time.Date(day.Year(), day.Month(), day.Day()-1, 23, 0, 0, 0, loc)
		episodes = append(episodes, health.CompletedSleepEpisode{ID: wake, Start: start, End: start.Add(7*time.Hour + 30*time.Minute), DurationAssessment: health.NightDurationPlausible})
	}
	got, err := calculateSleepDurationBalanceSQL(t.Context(), db, "2026-09-11", goals, coverage, episodes, loc)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func rangeInts(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

func TestSleepBalanceMeasuredPeriodThresholds(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	for _, tc := range []struct {
		measured     int
		state        string
		confidence   string
		wantBalance  bool
		wantReason   bool
		wantBalanceH float64
	}{
		{0, "incomplete", "normal", false, true, 0},
		{5, "incomplete", "normal", false, true, 0},
		{6, "partial", "low", true, false, 0.5 * 6},
		{13, "partial", "low", true, false, 0.5 * 13},
		{14, "complete", "normal", true, false, 0.5 * 14},
	} {
		got := balanceFixture(t, db, rangeInts(tc.measured), nil)
		if got.State != tc.state || got.Confidence != tc.confidence || got.MeasuredPeriods != tc.measured || got.RequiredPeriods != 14 {
			t.Fatalf("%d measured: state=%s confidence=%s measured=%d required=%d", tc.measured, got.State, got.Confidence, got.MeasuredPeriods, got.RequiredPeriods)
		}
		if (got.BalanceHours != nil) != tc.wantBalance || (got.IncompleteReason != "") != tc.wantReason {
			t.Fatalf("%d measured: balance=%v reason=%q", tc.measured, got.BalanceHours, got.IncompleteReason)
		}
		if tc.wantBalance && math.Abs(*got.BalanceHours-tc.wantBalanceH) > 1e-9 {
			t.Fatalf("%d measured: balance %v want %v (7.5 h slept vs default 7 h)", tc.measured, *got.BalanceHours, tc.wantBalanceH)
		}
		if got.GoalSource != "default" || len(got.Periods) != tc.measured {
			t.Fatalf("%d measured: goal_source=%s periods=%d", tc.measured, got.GoalSource, len(got.Periods))
		}
	}
}

func TestSleepBalanceManualVersusDefaultGoalAndMissingNeverAddsDebt(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	manual := []health.SleepGoal{{EffectiveDate: "2026-08-01", Hours: 8, Version: "manual-v1"}}
	got := balanceFixture(t, db, rangeInts(14), manual)
	if got.GoalSource != "manual" || got.BalanceHours == nil || math.Abs(*got.BalanceHours+7) > 1e-9 {
		t.Fatalf("manual 8 h goal: source=%s balance=%v want -7", got.GoalSource, got.BalanceHours)
	}
	// A goal effective mid-window leaves earlier periods on the default.
	mixed := balanceFixture(t, db, rangeInts(14), []health.SleepGoal{{EffectiveDate: "2026-09-05", Hours: 8, Version: "manual-v1"}})
	if mixed.GoalSource != "mixed" {
		t.Fatalf("mixed goals reported %q", mixed.GoalSource)
	}
	// Dropping measured nights changes coverage, never the per-night deficit:
	// every night is +0.5 h against the default, so fewer measured nights can
	// only shrink the surplus and never produce a deficit from a gap.
	prev := 1e9
	for _, n := range []int{14, 10, 6} {
		b := balanceFixture(t, db, rangeInts(n), nil)
		if b.BalanceHours == nil || *b.BalanceHours < 0 || *b.BalanceHours >= prev {
			t.Fatalf("%d measured: balance %v after %v", n, b.BalanceHours, prev)
		}
		prev = *b.BalanceHours
	}
	// Scattered coverage (not a suffix) is balanced over measured periods only.
	scattered := balanceFixture(t, db, []int{0, 2, 3, 6, 9, 12}, nil)
	if scattered.State != "partial" || scattered.BalanceHours == nil || math.Abs(*scattered.BalanceHours-3) > 1e-9 {
		t.Fatalf("scattered: %+v", scattered)
	}
}
