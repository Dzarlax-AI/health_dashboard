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

func TestNewSleepNightsResponseUsesCanonicalEfficiency(t *testing.T) {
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

	got := NewSleepNightsResponse("2026-10-01", "2026-10-06", series)
	if len(got.Nights) != 3 || got.Nights[0].Date != "2026-10-04" || got.Nights[2].Date != "2026-10-06" {
		t.Fatalf("order: %+v", got.Nights)
	}
	n := got.Nights[0]
	want := health.ComputeSleepEfficiency(health.SleepRow{Total: &series.Total[0].Qty, Awake: &series.Awake[0].Qty,
		Deep: &series.Deep[0].Qty, REM: &series.REM[0].Qty, Core: &series.Core[0].Qty})
	if !n.EfficiencyValid || n.Efficiency == nil || math.Abs(*n.Efficiency-math.Round(*want.Efficiency*1000)/10) > 1e-9 {
		t.Fatalf("efficiency %+v want %+v", n, want)
	}
	if got.Nights[1].EfficiencyValid || got.Nights[1].Efficiency != nil || got.Nights[1].EfficiencyReason != health.SleepEligibilitySleepTotalOutOfRange {
		t.Fatalf("short night: %+v", got.Nights[1])
	}
	if z := got.Nights[2]; !z.EfficiencyValid || z.EfficiencyReason != health.SleepEligibilityOKAwakeStructuralZero || z.Efficiency == nil || *z.Efficiency != 100 {
		t.Fatalf("structural zero: %+v", z)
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
