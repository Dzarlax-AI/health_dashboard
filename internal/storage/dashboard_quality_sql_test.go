package storage

import (
	"testing"
	"time"

	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

// The primary SQL path of the dashboard sleep quality against results pinned
// from the former Go ComputeSleepQualityBreakdown. The fixture
// experiments/dbt_metrics/fixtures/golden/sleep_quality_cases.json holds every
// input and result; it was generated once before the Go formula was deleted.
func TestDashboardQualityPrimarySQL(t *testing.T) {
	db, done := testDB(t)
	defer done()
	var cases []struct {
		Name     string
		Evidence *health.ReadinessEvidenceInput
		Want     *health.SleepQualityBreakdown
	}
	goldenfix.Read(t, "sleep_quality_cases.json", &cases)
	if len(cases) == 0 {
		t.Fatal("empty fixture")
	}
	for _, c := range cases {
		d := health.RawMetrics{ReadinessEvidence: c.Evidence}
		_, _, got, _, err := db.briefingMetrics(t.Context(), &d, "")
		if err != nil {
			t.Fatal(err)
		}
		goldenfix.Check(t, c.Name, got, c.Want)
	}
}

// The duration term is min(1, total/need): need is the manual sleep goal in
// force on the evidence date, else 7 h (audit sleep #6).
func TestDashboardQualityUsesSleepGoal(t *testing.T) {
	db, done := testDB(t)
	defer done()
	var cases []struct {
		Name     string
		Evidence *health.ReadinessEvidenceInput
	}
	goldenfix.Read(t, "sleep_quality_cases.json", &cases)
	var evidence *health.ReadinessEvidenceInput
	for _, c := range cases {
		if c.Name == "final" {
			evidence = c.Evidence // 7 h night
		}
	}
	if evidence == nil {
		t.Fatal("fixture case final missing")
	}
	evidence.Date = "2026-01-10"
	duration := func() int {
		d := health.RawMetrics{ReadinessEvidence: evidence}
		got, err := db.dashboardSleepQuality(t.Context(), &d)
		if err != nil {
			t.Fatal(err)
		}
		return got.DurationPct
	}
	if got := duration(); got != 100 {
		t.Fatalf("7 h without a goal = %d%%, want 100", got)
	}
	if err := db.SaveSleepGoal(t.Context(), health.SleepGoal{EffectiveDate: "2000-01-01", Hours: 8, Version: "t"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := duration(); got != 88 {
		t.Fatalf("7 h with an 8 h goal = %d%%, want 88", got)
	}
}
