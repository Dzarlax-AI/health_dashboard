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
			{"stress that stays", Material{Stress: &Stress{Hour: 12, Still: true}}, w.stressStays},
			{"stress with nothing known since", Material{Stress: &Stress{Hour: 12}}, ""},
			{"a good night and a low recovery", Material{Facts: []Fact{long, low}, Decision: Decision{Reasons: []string{"recovery_low"}}}, ""},
			{"a good night and a poor morning", Material{Facts: []Fact{long, low}, Answers: []Answer{{Answer: "meh"}}}, ""},
			{"a good night and a poor day before", Material{Facts: []Fact{long, low}, Answers: []Answer{{DaysAgo: 1, Answer: "meh"}}}, w.rested},
			{"a bad night and a great morning", Material{Facts: []Fact{short, high}, Answers: []Answer{{Answer: "great"}}}, ""},
			{"clearly more steps by the evening", Material{Facts: []Fact{{Metric: "steps", Value: 9000, Usual: 7000, Importance: 1}, fact("energy", 18, 45)}}, w.spent},
			{"few steps, though more than usual", Material{Facts: []Fact{{Metric: "steps", Value: 1000, Usual: 700}, fact("energy", 18, 45)}}, ""},
			{"a few steps more in the morning", Material{Hour: 9, Facts: []Fact{{Metric: "steps", Value: 350, Usual: 300}, fact("energy", 18, 45)}}, ""},
			{"calmer nights of the week", Material{Facts: []Fact{calmer}}, w.calmerNights},
		} {
			c.m.Date = "2026-06-30"
			if c.m.Hour == 0 {
				c.m.Hour = 20
			}
			in, ok := Build(c.m, conclusion.Brief{Kind: "calm"}, lang, name)
			if !ok || in.Takeaway != c.want {
				t.Errorf("%s, %s: %v %q, want %q", lang, c.name, ok, in.Takeaway, c.want)
			}
		}
	}
}
