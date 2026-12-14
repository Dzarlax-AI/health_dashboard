package health

import (
	"math"
	"testing"
)

func TestSleepGoalBounds(t *testing.T) {
	for _, h := range []float64{4.99, 5, 11, 11.01, math.NaN(), math.Inf(1)} {
		err := ValidateSleepGoal(SleepGoal{Version: "manual-goal-v1", EffectiveDate: "2026-01-10", Hours: h})
		if (err == nil) != (h >= 5 && h <= 11) {
			t.Errorf("%v: %v", h, err)
		}
	}
}
func TestSleepSectionDurationAndRegularity(t *testing.T) {
	for _, tc := range []struct {
		h    float64
		n    int
		deep float64
		want string
	}{
		{4.99, 10, 1, "low"}, {5, 9, 0.6, "low"}, {5, 10, 0.6, "fair"}, {6, 3, 0, "fair"}, {7, 10, 1.2, "good"},
	} {
		var d RawMetrics
		for i := 0; i < tc.n; i++ {
			d.Sleep = append(d.Sleep, tc.h)
			d.Deep = append(d.Deep, tc.deep)
		}
		if got := scoreSleep(d, GetStrings("en")); got == nil || got.Status != tc.want {
			t.Errorf("%+v: %+v", tc, got)
		}
	}
}
