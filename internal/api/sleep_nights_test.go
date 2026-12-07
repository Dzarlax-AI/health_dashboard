package api

import (
	"math"
	"testing"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

func pts(date string, qty float64) []storage.DataPoint {
	return []storage.DataPoint{{Date: date, Qty: qty}}
}

func TestNewSleepNightsResponseAttachesDBTAssessment(t *testing.T) {
	series := SleepNightMetricSeries{
		Total: append(pts("2026-10-04", 7.5), pts("2026-10-05", 2)...),
		Deep:  pts("2026-10-04", 1.5), REM: pts("2026-10-04", 1.5), Core: pts("2026-10-04", 4.5),
		Awake: pts("2026-10-04", 0.5),
		// Staged night with no awake row: structural zero, efficiency 100.
	}
	series.Total = append(series.Total, pts("2026-10-06", 6)...)
	series.Deep = append(series.Deep, pts("2026-10-06", 1)...)
	series.REM = append(series.REM, pts("2026-10-06", 1.5)...)
	series.Core = append(series.Core, pts("2026-10-06", 3.5)...)

	ptr := func(v float64) *float64 { return &v }
	series.Assessments = map[string]storage.SleepNightAssessment{
		"2026-10-04": {Efficiency: health.SleepEfficiencyResult{Eligible: true, EligibilityReason: health.SleepEligibilityOK, Efficiency: ptr(7.5 / 8)},
			Coverage: "complete", InBedHours: ptr(8), StagePct: &storage.SleepStagePct{Deep: 20, REM: 20, Core: 60}},
		"2026-10-05": {Efficiency: health.SleepEfficiencyResult{EligibilityReason: health.SleepEligibilitySleepTotalOutOfRange}},
		"2026-10-06": {Efficiency: health.SleepEfficiencyResult{Eligible: true, EligibilityReason: health.SleepEligibilityOKAwakeStructuralZero, Efficiency: ptr(1)}},
	}
	if rows := SleepNightRows(series); len(rows) != 3 || rows[0].Date != "2026-10-04" || rows[0].Core == nil {
		t.Fatalf("rows: %+v", rows)
	}
	got := NewSleepNightsResponse("2026-10-01", "2026-10-06", series)
	if len(got.Nights) != 3 || got.Nights[0].Date != "2026-10-04" || got.Nights[2].Date != "2026-10-06" {
		t.Fatalf("order: %+v", got.Nights)
	}
	n := got.Nights[0]
	if !n.EfficiencyValid || n.Efficiency == nil || math.Abs(*n.Efficiency-93.8) > 1e-9 {
		t.Fatalf("efficiency %+v", n)
	}
	if n.Coverage == nil || *n.Coverage != "complete" || n.InBedHours == nil || *n.InBedHours != 8 || n.StagePct == nil || n.StagePct.Core != 60 {
		t.Fatalf("composition %+v", n)
	}
	if got.Nights[1].EfficiencyValid || got.Nights[1].Efficiency != nil || got.Nights[1].EfficiencyReason != health.SleepEligibilitySleepTotalOutOfRange || got.Nights[1].Coverage != nil {
		t.Fatalf("short night: %+v", got.Nights[1])
	}
	if z := got.Nights[2]; !z.EfficiencyValid || z.EfficiencyReason != health.SleepEligibilityOKAwakeStructuralZero || z.Efficiency == nil || *z.Efficiency != 100 {
		t.Fatalf("structural zero: %+v", z)
	}
	// Without an assessment a night reports no data rather than a guess.
	bare := NewSleepNightsResponse("a", "b", SleepNightMetricSeries{Total: pts("2026-10-04", 7)}).Nights[0]
	if bare.EfficiencyValid || bare.EfficiencyReason != health.SleepEligibilityDataMissing {
		t.Fatalf("unassessed: %+v", bare)
	}
}

func TestMetricDataSummaryAndReadinessChange(t *testing.T) {
	if NewMetricDataSummary(nil, "AVG") != nil {
		t.Fatal("empty must omit summary")
	}
	s := NewMetricDataSummary([]storage.DataPoint{{Qty: 4}, {Qty: 10}, {Qty: 7}}, "SUM")
	if s.Last != 7 || s.Avg != 7 || s.Min != 4 || s.Max != 10 || s.Points != 3 || s.Aggregation != "SUM" {
		t.Fatalf("summary %+v", s)
	}
	if NewReadinessChange([]health.ReadinessPoint{{Date: "a", Score: 50}}) != nil {
		t.Fatal("single point has no change")
	}
	c := NewReadinessChange([]health.ReadinessPoint{{Date: "2026-01-01", Score: 60}, {Date: "x", Score: 1}, {Date: "2026-01-03", Score: 52}})
	if c.Delta != -8 || c.FromDate != "2026-01-01" || c.ToDate != "2026-01-03" {
		t.Fatalf("change %+v", c)
	}
}
