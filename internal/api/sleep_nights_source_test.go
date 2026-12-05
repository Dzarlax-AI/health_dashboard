package api

import (
	"testing"

	"health-receiver/internal/storage"
)

func TestNewSleepNightsResponseSourceAndStagesMeasured(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	series := SleepNightMetricSeries{
		// The day reads mixed a stage value from another source; the picked
		// (coarse) source must win and hide it.
		Total: append(pts("2026-10-04", 4), pts("2026-10-05", 7)...),
		Deep:  pts("2026-10-04", 1.2),
		Sources: map[string]storage.SleepNightSource{
			"2026-10-04": {Source: "RingConn", Unspecified: f(4)},
			"2026-10-05": {Source: "Watch", Deep: f(0), REM: f(1), Core: f(6)},
		},
	}
	got := NewSleepNightsResponse("2026-10-01", "2026-10-05", series)
	coarse, staged := got.Nights[0], got.Nights[1]
	if coarse.Source == nil || *coarse.Source != "RingConn" || coarse.StagesMeasured == nil || *coarse.StagesMeasured || coarse.DeepHours != nil {
		t.Fatalf("coarse: %+v", coarse)
	}
	if staged.StagesMeasured == nil || !*staged.StagesMeasured || staged.DeepHours == nil || *staged.DeepHours != 0 {
		t.Fatalf("a measured zero stays: %+v", staged)
	}
	none := NewSleepNightsResponse("a", "b", SleepNightMetricSeries{Total: pts("2026-10-04", 7)}).Nights[0]
	if none.Source != nil || none.StagesMeasured != nil {
		t.Fatalf("unknown source: %+v", none)
	}
}
