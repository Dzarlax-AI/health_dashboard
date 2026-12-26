package dayfacts

import (
	"strings"
	"testing"
)

func plainName(s string) string { return s }

func night(facts ...Fact) Material {
	return Material{Date: "2026-06-30", Hour: 13, Facts: facts, Decision: Decision{Kind: "room", Part: "day"}}
}

func TestBuildNote(t *testing.T) {
	recovery := Fact{Metric: "recovery", Value: 60, Usual: 70, Worse: true}
	sleep := Fact{Metric: "sleep", Value: 9, Usual: 7.5, Notable: true}
	pulse := Fact{Metric: "night_hr", Value: 50, Usual: 56, Notable: true}
	weak := pulse
	weak.Held = "single_sign"
	energy := Fact{Metric: "energy", Value: 60, Usual: 60}
	for _, c := range []struct {
		name, section string
		m             Material
		want          bool
	}{
		{"a long night", "sleep", night(sleep), true},
		{"an ordinary night", "sleep", night(Fact{Metric: "sleep", Value: 7.5, Usual: 7.5}), false},
		{"recovery repeats the length of the night", "recovery", night(recovery, sleep), false},
		{"recovery with a calm pulse", "recovery", night(recovery, pulse), true},
		{"recovery with a weak sign", "recovery", night(recovery, weak), false},
		{"no measure of its own", "recovery", night(pulse), false},
		{"ordinary energy", "energy", night(energy), false},
	} {
		if _, ok := BuildNote(c.m, "en", c.section, plainName); ok != c.want {
			t.Errorf("%s: %v", c.name, ok)
		}
	}
	partial := night(sleep)
	partial.NightPartial = true
	if _, ok := BuildNote(partial, "en", "sleep", plainName); ok {
		t.Error("a night that is not over got a note")
	}
	walked, played := night(energy), night(energy)
	walked.Workouts, played.Workouts = []Workout{{Name: "Walking", Minutes: 20}}, []Workout{{Name: "Tennis", Minutes: 60}}
	if _, ok := BuildNote(walked, "en", "energy", plainName); ok {
		t.Error("a walk alone is told of")
	}
	if _, ok := BuildNote(played, "en", "energy", plainName); !ok {
		t.Error("tennis is not told of")
	}
}

func TestNoteMeaningFollowsShownValues(t *testing.T) {
	meaning := func(hours float64) string {
		in, _ := BuildNote(night(Fact{Metric: "sleep", Value: hours, Usual: 7.5, Notable: true}), "en", "sleep", plainName)
		return in.Meaning()
	}
	if meaning(9) == meaning(9.1) {
		t.Error("the text holds the value, so a corrected night needs a new one")
	}
	if meaning(9) != meaning(9.001) {
		t.Error("a correction no text can show changes the meaning")
	}
	if meaning(9) == meaning(5) {
		t.Error("a short and a long night mean the same")
	}
}

func TestBuildSession(t *testing.T) {
	past := make([]PastSession, 6)
	for i := range past {
		past[i] = PastSession{DaysAgo: i + 1, Minutes: 20}
	}
	build := func(minutes float64) (Input, bool) {
		return BuildSession("2026-06-30", Workout{Name: "Walking", Minutes: minutes}, past, nil, nil, "en", "Walking")
	}
	if in, ok := build(20); ok {
		t.Errorf("an ordinary walk: %v", in.Story)
	}
	if in, ok := build(40); !ok || !strings.Contains(strings.Join(in.Story, " "), "longer than any") {
		t.Errorf("the longest walk: %v", in.Story)
	}
}

func TestMeaningIgnoresOrder(t *testing.T) {
	a, b, quiet := Item{ID: "energy", Side: -1, Notable: true}, Item{ID: "steps", Side: 1, Notable: true}, Item{ID: "load"}
	one, two := Input{Main: &a, Other: []Item{b}}, Input{Main: &b, Other: []Item{a, quiet}}
	if one.CardMeaning() != two.CardMeaning() {
		t.Fatal("order or a fact that does not stand out changed the card")
	}
	if two.Other = []Item{quiet, a}; two.Meaning() != (Input{Main: &a, Other: []Item{b, quiet}}).Meaning() {
		t.Fatal("order changed the note")
	}
	if a.Side = 0; one.CardMeaning() == two.CardMeaning() {
		t.Fatal("a changed side must count")
	}
}

func TestBuildSessionOfAGame(t *testing.T) {
	km := func(v float64) *float64 { return &v }
	past := []PastSession{{DaysAgo: 7, Minutes: 55, KM: km(2.5)}, {DaysAgo: 14, Minutes: 58, KM: km(1.9)}, {DaysAgo: 35, Minutes: 53, KM: km(2.2)}, {DaysAgo: 42, Minutes: 50, KM: km(1.4)}}
	build := func(name string, minutes, distance float64, shape *PulseShape) string {
		in, _ := BuildSession("2026-06-30", Workout{Name: name, Minutes: minutes, KM: km(distance)}, past, shape, nil, "en", name)
		return strings.Join(in.Story, "; ")
	}
	late, fell := 0.93, 34.0
	got := build("Tennis", 62, 2.0, &PulseShape{CalmStart: true, PeakAt: &late, Fell: &fell})
	want := "tennis for the third week in a row, again on Tuesday; longer than any of the last sessions of this kind, and there were 4; " +
		"the start was calm, the pulse rose later; the pulse was highest towards the end; after that the pulse came down quickly"
	if got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
	if got := build("Badminton", 54, 4, nil); strings.Contains(got, "pace") || strings.Contains(got, "distance") {
		t.Errorf("a distance on a court: %q", got)
	}
	if got := build("Outdoor Run", 54, 1.5, nil); !strings.Contains(got, "a slower pace than usual") {
		t.Errorf("a slow run: %q", got)
	}
	if got := build("Yoga", 54, 0, &PulseShape{PeakAt: &late, Fell: &fell}); strings.Contains(got, "pulse") {
		t.Errorf("a peak in yoga: %q", got)
	}
}

func TestStepsOfAWorkoutAreNotWalking(t *testing.T) {
	for _, c := range []struct {
		steps, sport float64
		want         bool
	}{{5000, 0, true}, {5000, 2500, false}, {9000, 2500, true}, {1000, 900, true}} {
		m := withoutSportSteps(Material{SportSteps: c.sport, Facts: []Fact{{Metric: "steps", Value: c.steps, Usual: 3000}, {Metric: "load"}}})
		if got := len(m.Facts) == 2; got != c.want {
			t.Errorf("%v of %v: kept %v", c.sport, c.steps, got)
		}
	}
}

// A free note may quote the mean of the week, so a corrected mean asks for a new one.
func TestFreeNoteMeaningHoldsTheWeek(t *testing.T) {
	in := Input{Free: true, Other: []Item{{ID: "sleep", Value: "6 h", Usual: "7 h", Week: "6 h 30 min"}}}
	before := in.Meaning()
	if in.Other[0].Week = "6 h 40 min"; in.Meaning() == before {
		t.Fatal("a corrected mean of the week keeps the old note")
	}
}
