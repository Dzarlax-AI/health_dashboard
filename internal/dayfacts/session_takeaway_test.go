package dayfacts

import (
	"strings"
	"testing"
)

func TestSessionTakeaway(t *testing.T) {
	v := func(f float64) *float64 { return &f }
	run := func(minutes, hr, km, kcal float64) Workout {
		return Workout{Name: "Outdoor Run", Minutes: minutes, HR: v(hr), KM: v(km), KCal: v(kcal)}
	}
	past := []PastSession{}
	for i := range 3 {
		past = append(past, PastSession{DaysAgo: 7 * (i + 1), Minutes: 40, HR: v(140), KM: v(8), KCal: v(500)})
	}
	for _, c := range []struct {
		name string
		s    Workout
		past []PastSession
		want string
		load int
	}{
		{"as ever", run(40, 140, 8, 500), past, "the same load as usual", 0},
		{"longer", run(60, 140, 12, 750), past, "through length, not intensity", 1},
		{"longer without more energy", run(60, 140, 12, 500), past, "no bigger load", 0},
		{"quicker with a higher pulse", run(36, 150, 8, 500), past, "more intense workout than usual", 1},
		{"quicker with the same pulse", run(36, 140, 8, 500), past, "come easily", 0},
		{"same pace, lower pulse", run(40, 130, 8, 450), past, "easier than usual", -1},
		{"slower with a higher pulse", run(46, 150, 8, 520), past, "harder than usual", 1},
		{"shorter and calmer", run(20, 130, 4, 220), past, "shorter and calmer than usual", -1},
		{"beside the last one", run(60, 140, 12, 750), past[:1], "than last time", 1},
		{"nothing to compare with", run(40, 140, 8, 500), nil, "", 0},
	} {
		l := words["en"]
		got, load := sessionTakeaway(l.measures(c.s, c.past, "en"), "en")
		if !strings.Contains(got, c.want) || (c.want == "") != (got == "") || load != c.load {
			t.Errorf("%s: %q %d", c.name, got, load)
		}
	}
}
