package storage

import (
	"testing"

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
