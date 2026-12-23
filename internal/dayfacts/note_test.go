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

func TestNoteMeaningIgnoresNumbers(t *testing.T) {
	meaning := func(hours float64) string {
		in, _ := BuildNote(night(Fact{Metric: "sleep", Value: hours, Usual: 7.5, Notable: true}), "en", "sleep", plainName)
		return in.Meaning()
	}
	if meaning(9) != meaning(9.1) {
		t.Error("a small correction changes the meaning")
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
		return BuildSession("2026-06-30", Workout{Name: "Walking", Minutes: minutes}, past, nil, "en", "Walking")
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
