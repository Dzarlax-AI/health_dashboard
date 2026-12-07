package health

import (
	"testing"
)

func TestReadinessBand_MonotonicBoundaries(t *testing.T) {
	cases := []struct {
		score int
		want  string
	}{
		{0, "low"},
		{49, "low"},
		{50, "fair"},
		{79, "fair"},
		{80, "optimal"},
		{100, "optimal"},
	}
	for _, c := range cases {
		if got := ReadinessBand(c.score); got != c.want {
			t.Fatalf("ReadinessBand(%d) = %q, want %q", c.score, got, c.want)
		}
	}
}

func TestScoreSleep_StatusFloorPreventsShortSleepGood(t *testing.T) {
	sri := 82.0
	sec := scoreSleep(RawMetrics{
		Sleep:                 []float64{5.8, 5.9, 5.7, 7.4, 7.5, 7.4, 7.5},
		Deep:                  []float64{1.5, 1.4, 1.4},
		Awake:                 []float64{0.1, 0.1, 0.1},
		SleepRegularityIndex:  &sri,
		SleepRegularityNights: 14,
	}, GetStrings("en"))
	if sec == nil {
		t.Fatalf("scoreSleep returned nil")
	}
	if sec.Status == "good" {
		t.Fatalf("short sleep status = %q, want not good", sec.Status)
	}
	if sec.Status != "fair" {
		t.Fatalf("short sleep status = %q, want fair", sec.Status)
	}
}

func repeatFloat(v float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func prependFloat(v float64, rest []float64) []float64 {
	out := make([]float64, 0, len(rest)+1)
	out = append(out, v)
	out = append(out, rest...)
	return out
}

func alternatingFloat(a, b float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		if i%2 == 0 {
			out[i] = a
		} else {
			out[i] = b
		}
	}
	return out
}
