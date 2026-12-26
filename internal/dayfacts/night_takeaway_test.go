package dayfacts

import (
	"strings"
	"testing"
)

func TestNightTakeaway(t *testing.T) {
	build := func(sleep, pulse, variability float64, nights ...float64) Material {
		m := Material{Story: Story{Nights: map[int]float64{0: sleep}}, Facts: []Fact{
			{Metric: "sleep", Value: sleep, Usual: 7.5}, {Metric: "night_hr", Value: pulse, Usual: 54}, {Metric: "night_hrv", Value: variability, Usual: 50},
		}}
		for i, h := range nights {
			m.Story.Nights[i+1] = h
		}
		return m
	}
	w := nightTakeaways["en"]
	for _, c := range []struct {
		name, section string
		m             Material
		want          string
		load          int
	}{
		{"short and tense", "sleep", build(6, 60, 50), w.unrested, 1},
		{"long and calm", "sleep", build(9, 50, 50), w.rested, -1},
		{"one short night proves nothing", "sleep", build(6, 54, 50, 7.5), w.shortOnce, 0},
		{"a run of short nights", "sleep", build(6, 54, 50, 6.2, 7.5), strings.Replace(w.shortRun, "%d", "2", 1), 1},
		{"long after short", "sleep", build(9, 54, 50, 6), w.caughtUp, 0},
		{"ordinary", "sleep", build(7.5, 54, 50), w.usual, 0},
		{"calm body", "recovery", build(7.5, 50, 60), w.good, -1},
		{"tense body", "recovery", build(7.5, 60, 40), w.bad, 1},
		{"signs disagree", "recovery", build(7.5, 60, 60), w.mixed, 0},
		{"short but calm", "recovery", build(6, 50, 50), w.shortCalm, 0},
		{"long but tense", "recovery", build(9, 60, 50), w.longTense, 1},
		{"no pulse", "recovery", Material{Facts: []Fact{{Metric: "sleep", Value: 6, Usual: 7.5}}}, "", 0},
	} {
		if text, load := nightTakeaway(c.m, c.section, "en"); text != c.want || load != c.load {
			t.Errorf("%s: %q %d", c.name, text, load)
		}
	}
	partial := build(4, 54, 50)
	partial.NightPartial = true
	if text, _ := nightTakeaway(partial, "sleep", "en"); text != "" {
		t.Errorf("a night that is not over: %q", text)
	}
	if partial.Facts[1].Value = 50; true {
		if text, _ := nightTakeaway(partial, "recovery", "en"); text != w.good {
			t.Errorf("a partial night is judged by its length: %q", text)
		}
	}
}
