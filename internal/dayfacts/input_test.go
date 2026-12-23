package dayfacts

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"health-receiver/internal/conclusion"
)

func ptr[T any](v T) *T { return &v }

func name(s string) string { return "Теннис" }

func TestBuildStrings(t *testing.T) {
	m := Material{Date: "2026-06-30", Hour: 20, Decision: Decision{Kind: "usual", Part: "evening"}, Facts: []Fact{
		{Metric: "night_hr", Value: 51, Usual: 55, DaysLowest: ptr(61), Week: ptr(54.0), WeekBefore: ptr(57.0), WeekImportance: 1, Importance: 3, Notable: true},
		{Metric: "sleep", Value: 9.2167, Usual: 7.5, DaysHighest: ptr(22), Importance: 2.5, Notable: true},
		{Metric: "steps", Value: 8417, Usual: 1004, Importance: 1, Held: "day_goes_on"},
		{Metric: "load", Value: 56, Usual: 40, Importance: 0.5},
		{Metric: "energy", Value: 68, Usual: 70, Importance: 0.4},
		{Metric: "night_hrv", Value: 42, Usual: 40, Importance: 0.3, Held: "single_sign"},
		{Metric: "recovery", Value: 78, Usual: 70, Importance: 0},
	}, Workouts: []Workout{{Name: "Tennis", Minutes: 90, HR: ptr(142.4), KM: ptr(5.24), UsualMinutes: ptr(61.0), UsualHR: ptr(138.0)}},
		Answers: []Answer{{DaysAgo: 0, Answer: "great"}, {DaysAgo: 2, Answer: "meh"}}}
	in, ok := Build(m, conclusion.Brief{Kind: "room", Conclusion: "c", Action: "a"}, "ru", name)
	if !ok {
		t.Fatal("nothing to say")
	}
	if !in.DayFinished && in.Time != "20:00" || in.DayFinished || in.Main.ID != "night_hr" || in.Shift != nil {
		t.Fatalf("%+v", in)
	}
	if in.Main.Value != "51 уд/мин" || in.Main.Place != "самое низкое за 61 день" || in.Main.Week != "54 уд/мин" || in.Main.WeekBefore != "57 уд/мин" {
		t.Errorf("main: %+v", in.Main)
	}
	var ids []string
	for _, f := range in.Other {
		ids = append(ids, f.ID)
	}
	if !slices.Equal(ids, []string{"sleep", "steps", "load", "energy"}) {
		t.Errorf("other: %v", ids)
	}
	got := map[string]Item{}
	for _, f := range in.Other {
		got[f.ID] = f
	}
	if got["sleep"].Value != "9 ч 13 мин" || got["sleep"].Usual != "7 ч 30 мин" || got["sleep"].Place != "самый долгий сон за 22 дня" ||
		got["steps"].Value != "8 420 шагов" || got["steps"].Usual != "1 000 шагов" || got["steps"].Note != "день ещё идёт" ||
		got["load"].Value != "56%" || got["energy"].Value != "68 из 100" || !strings.Contains(got["steps"].Label, "к этому часу") {
		t.Errorf("other: %+v", got)
	}
	w := in.Workouts[0]
	if w.Duration != "1 ч 30 мин" || w.HeartRate != "142 уд/мин" || w.Distance != "5,2 км" || w.UsualMinutes != "1 ч 1 мин" {
		t.Errorf("workout: %+v", w)
	}
	if in.Answers[0].When != "сегодня" || in.Answers[1].When != "2 дня назад" || !in.Decision.TrainingAllowed {
		t.Errorf("answers %+v decision %+v", in.Answers, in.Decision)
	}
	raw, _ := json.Marshal(in)
	if strings.Contains(string(raw), "Notable") || strings.Contains(string(raw), `"Kind"`) {
		t.Errorf("internal fields leak: %s", raw)
	}
	if r, _ := Build(m, conclusion.Brief{Kind: "room", Restricted: true}, "ru", name); r.Decision.TrainingAllowed {
		t.Error("a restriction forbids training")
	}
}

func TestPlaceAndPlurals(t *testing.T) {
	cases := []struct {
		lang string
		days int
		want string
	}{
		{"ru", 21, "самое низкое за 21 день"}, {"ru", 22, "самое низкое за 22 дня"}, {"ru", 11, "самое низкое за 11 дней"},
		{"ru", 14, "самое низкое за 14 дней"}, {"ru", 30, "самое низкое за 30 дней"}, {"ru", 112, "самое низкое за 112 дней"},
		{"en", 21, "the lowest in 21 days"}, {"sr", 21, "najniže za 21 dan"}, {"sr", 22, "najniže za 22 dana"}, {"sr", 11, "najniže za 11 dana"},
	}
	for _, c := range cases {
		m := Material{Facts: []Fact{{Metric: "night_hr", Value: 51, Usual: 55, DaysLowest: ptr(c.days), Importance: 3, Notable: true}}}
		in, _ := Build(m, conclusion.Brief{}, c.lang, name)
		if in.Main.Place != c.want {
			t.Errorf("%s %d: %q", c.lang, c.days, in.Main.Place)
		}
	}
}

func TestBuildOrdinaryDay(t *testing.T) {
	m := Material{Hour: 22, Decision: Decision{Kind: "usual", Part: "evening"}, Facts: []Fact{
		{Metric: "sleep", Value: 7.5, Usual: 7.5, Week: ptr(7.0), WeekBefore: ptr(7.6667), WeekImportance: 1.2},
		{Metric: "steps", Value: 8000, Usual: 8000, Week: ptr(9000.0), WeekBefore: ptr(7000.0), WeekImportance: 0.9},
	}}
	in, ok := Build(m, conclusion.Brief{Kind: "usual"}, "en", name)
	if !ok || in.Main != nil || !in.DayFinished || in.Shift.ID != "sleep" || in.Shift.Week != "7 h" || in.Shift.WeekBefore != "7 h 40 min" {
		t.Fatalf("%v %+v", ok, in)
	}
	m.Facts[0].WeekImportance, m.Facts[1].WeekImportance = 0.79, 0.5
	if _, ok := Build(m, conclusion.Brief{}, "en", name); ok {
		t.Error("nothing to say")
	}
	if _, ok := Build(m, conclusion.Brief{}, "de", name); ok {
		t.Error("unknown language")
	}
}

func TestNumbers(t *testing.T) {
	n := func(v, u string) Number { return Number{v, u} }
	cases := []struct {
		lang, text string
		want       []Number
	}{
		{"ru", "Сон 9 ч 13 мин при обычных 7 часов", []Number{n("553", UnitDuration), n("420", UnitDuration)}},
		{"en", "9h13m, then 45 minutes and 1 hour and 5 min", []Number{n("553", UnitDuration), n("45", UnitDuration), n("65", UnitDuration)}},
		{"ru", "Пульс 51 при обычных 55, самый низкий за 61 день", []Number{n("51", ""), n("55", ""), n("61", UnitDays)}},
		{"ru", "51 уд/мин, 51 удар в минуту, 42 мс, 56%, 56 процентов", []Number{n("51", UnitBPM), n("51", UnitBPM), n("42", UnitMS), n("56", UnitPercent), n("56", UnitPercent)}},
		{"ru", "8 420 шагов и 5,2 км к 20:00", []Number{n("8420", UnitSteps), n("5.2", UnitKM), n("20:00", UnitClock)}},
		{"ru", "8\u202f420 шагов, 78 из 100", []Number{n("8420", UnitSteps), n("78", ""), n("100", "")}},
		{"en", "8,420 steps, the lowest in 61 days, a 30-day run", []Number{n("8420", UnitSteps), n("61", UnitDays), n("30", UnitDays)}},
		{"sr", "8.420 koraka, 5,2 km, 9 h 13 min, 51 otk/min, 61 dan", []Number{n("8420", UnitSteps), n("5.2", UnitKM), n("553", UnitDuration), n("51", UnitBPM), n("61", UnitDays)}},
		{"ru", "VO2 и SpO2 без чисел", nil},
	}
	for _, c := range cases {
		if got := Numbers(c.text, c.lang); !slices.Equal(got, c.want) {
			t.Errorf("%q: %v, want %v", c.text, got, c.want)
		}
	}
	set := NumberSet{n("51", UnitBPM): true, n("553", UnitDuration): true}
	if !set.Has(n("51", "")) || set.Has(n("51", UnitPercent)) || set.Has(n("553", "")) {
		t.Error("unit rules")
	}
}
