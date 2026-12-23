package dayfacts

import (
	"testing"

	"health-receiver/internal/conclusion"
)

func TestTakeaway(t *testing.T) {
	fact := func(metric string, value, usual float64) Fact {
		return Fact{Metric: metric, Value: value, Usual: usual, Importance: 3, Notable: true}
	}
	long, short := fact("sleep", 9.5, 7.5), fact("sleep", 4.5, 7.5)
	low, high := fact("night_hr", 48, 55), fact("night_hr", 64, 55)
	week, before := 52.0, 56.0
	calmer := Fact{Metric: "night_hr", Value: 54, Usual: 55, Week: &week, WeekBefore: &before, WeekImportance: 2}
	for lang, w := range takeaways {
		for _, c := range []struct {
			name string
			m    Material
			want string
		}{
			{"a long night with a low pulse", Material{Facts: []Fact{long, low}}, w.rested},
			{"a short night with a high pulse", Material{Facts: []Fact{short, high}}, w.unrested},
			{"a short night and little energy", Material{Facts: []Fact{short, fact("energy", 18, 45)}}, w.shortAndWeak},
			{"a rare pulse a little below the usual", Material{Facts: []Fact{fact("sleep", 8.1, 7.5), fact("night_hr", 51, 55)}}, w.rested},
			{"much walking and little energy", Material{Facts: []Fact{fact("steps", 12000, 7000), fact("energy", 18, 45)}}, w.spent},
			{"little energy alone", Material{Facts: []Fact{fact("energy", 18, 45)}}, ""},
			{"a long night alone", Material{Facts: []Fact{long}}, ""},
			{"signs that disagree", Material{Facts: []Fact{long, high}}, ""},
			{"a night not all there", Material{Facts: []Fact{short, high}, NightPartial: true}, ""},
			{"stress that passed", Material{Facts: []Fact{long, low}, Stress: &Stress{Hour: 12, Settled: true}}, w.stressPassed},
			{"stress that stays", Material{Stress: &Stress{Hour: 12}}, w.stressStays},
			{"calmer nights of the week", Material{Facts: []Fact{calmer}}, w.calmerNights},
		} {
			c.m.Date, c.m.Hour = "2026-06-30", 20
			in, ok := Build(c.m, conclusion.Brief{Kind: "calm"}, lang, name)
			if !ok || in.Takeaway != c.want {
				t.Errorf("%s, %s: %v %q, want %q", lang, c.name, ok, in.Takeaway, c.want)
			}
		}
	}
}
