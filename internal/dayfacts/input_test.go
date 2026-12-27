package dayfacts

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"health-receiver/internal/conclusion"
)

func ptr[T any](v T) *T { return &v }

func name(s string) string { return "Теннис" }

func TestBuildStrings(t *testing.T) {
	m := Material{Date: "2026-06-30", Hour: 20, Decision: Decision{Kind: "usual", Part: "evening"}, Facts: []Fact{
		{Metric: "night_hr", Value: 51, Usual: 55, DaysLowest: ptr(61), Importance: 3, Notable: true},
		{Metric: "sleep", Value: 9.2167, Usual: 7.5, DaysHighest: ptr(22), Importance: 2.5, Notable: true},
		{Metric: "steps", Value: 8417, Usual: 1004, Importance: 1, Held: "day_goes_on"},
		{Metric: "load", Value: 56, Usual: 40, Importance: 0.5},
		{Metric: "energy", Value: 68, Usual: 70, Importance: 0.4},
		{Metric: "night_hrv", Value: 42, Usual: 40, Importance: 0.3, Held: "single_sign"},
		{Metric: "recovery", Value: 78, Usual: 70, Importance: 0},
	}, Workouts: []Workout{{Name: "Outdoor Run", Minutes: 90, HR: ptr(142.4), KM: ptr(5.24), UsualMinutes: ptr(61.0), UsualHR: ptr(138.0)}},
		Answers: []Answer{{DaysAgo: 0, Answer: "great"}, {DaysAgo: 2, Answer: "meh"}}}
	in, ok := Build(m, conclusion.Brief{Kind: "room", Conclusion: "c", Action: "a"}, "ru", name)
	if !ok {
		t.Fatal("nothing to say")
	}
	if !in.DayFinished && in.Time != "20:00" || in.DayFinished || in.Main.ID != "night_hr" {
		t.Fatalf("%+v", in)
	}
	if in.Main.Value != "51 уд/мин" || in.Main.Place != "самое низкое за 61 день" {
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

func TestBuildSilentDay(t *testing.T) {
	night := Fact{Metric: "sleep", Value: 7.5, Usual: 7.5, Importance: 1}
	for kind, want := range map[string]bool{"usual": false, "calm": false, "quiet": false, "bed": true} {
		m := Material{Date: "2026-06-30", Hour: 22, Decision: Decision{Kind: kind}, Facts: []Fact{night}}
		if _, ok := Build(m, conclusion.Brief{Kind: kind}, "en", name); ok != want {
			t.Errorf("%s without news: %v", kind, ok)
		}
		m.Story = Story{Nights: map[int]float64{0: 8.5, 1: 8.5, 2: 7.5}}
		m.Facts = []Fact{{Metric: "sleep", Value: 8.5, Usual: 7.5, Importance: 1}}
		if in, ok := Build(m, conclusion.Brief{Kind: kind}, "en", name); !ok || !in.DayFinished || len(in.Story) == 0 {
			t.Errorf("%s with news: %v %+v", kind, ok, in)
		}
	}
	if _, ok := Build(Material{}, conclusion.Brief{Kind: "bed"}, "de", name); ok {
		t.Error("unknown language")
	}
}

func TestBuildOrdinaryDay(t *testing.T) {
	calm := conclusion.Brief{Kind: "calm"}
	shift := func(metric string, week, before, importance float64) Fact {
		return Fact{Metric: metric, Value: 7.5, Usual: 7.5, Week: &week, WeekBefore: &before, WeekImportance: importance}
	}
	for _, c := range []struct {
		name  string
		facts []Fact
		story Story
		want  string // empty: the ready phrase stays
	}{
		{"longer nights", []Fact{shift("sleep", 7.9, 7.2, 1.04)}, Story{}, "the nights of the last week were longer on average than a week earlier"},
		{"less walking", []Fact{shift("steps", 3000, 5000, 1.5)}, Story{}, "less walking on average over the last week than a week earlier"},
		{"a small shift", []Fact{shift("sleep", 7.5, 7.3, 0.4)}, Story{}, ""},
		{"a shift the last night denies", []Fact{{Metric: "night_hr", Value: 64, Usual: 55, Week: ptr(56.0), WeekBefore: ptr(58.0), WeekImportance: 2}}, Story{}, ""},
		{"a run of usual nights", []Fact{shift("sleep", 7.5, 7.5, 0)}, Story{Nights: map[int]float64{0: 7.5, 1: 7.4, 2: 7.6}}, "nights of the usual length in a row: 3"},
	} {
		in, ok := Build(Material{Date: "2026-06-30", Hour: 21, Facts: c.facts, Story: c.story}, calm, "en", name)
		if ok != (c.want != "") || ok && (len(in.Story) != 1 || in.Story[0] != c.want) {
			t.Errorf("%s: %v %q", c.name, ok, in.Story)
		}
	}
	// The subject stays while the numbers of the day move by the hour.
	for _, steps := range []float64{0.9, 1.1, 1.5} {
		for _, hour := range []int{10, 15, 22} {
			m := Material{Date: "2026-06-30", Hour: hour, Facts: []Fact{shift("sleep", 7.9, 7.2, 1.2), shift("steps", 6000, 4000, steps)}}
			if in, ok := Build(m, calm, "en", name); !ok || in.Story[0] != weekLines["en"]["sleep"][0] {
				t.Errorf("at %d with %v: %v %q", hour, steps, ok, in.Story)
			}
		}
	}
	if _, ok := Build(Material{Date: "2026-06-30", Hour: 10, Facts: []Fact{shift("steps", 6000, 4000, 1.5)}}, calm, "en", name); ok {
		t.Error("walking judged in the morning")
	}
	// A shift that lasts takes turns with the night, and weak findings stay out.
	m := Material{Facts: []Fact{shift("sleep", 7.9, 7.2, 1.04), {Metric: "night_hrv", Value: 40, Usual: 46, Importance: 0.4}},
		Story: Story{Nights: map[int]float64{0: 7.5, 1: 7.4, 2: 7.6}}}
	told := map[string]bool{}
	for _, m.Date = range []string{"2026-06-29", "2026-06-30"} {
		in, ok := Build(m, calm, "en", name)
		if !ok || len(in.Story) != 1 || len(in.Other) != 0 {
			t.Fatalf("%s: %v %+v", m.Date, ok, in)
		}
		told[in.Story[0]] = true
	}
	if len(told) != 2 {
		t.Errorf("the same subject twice: %v", told)
	}
	for lang, want := range map[string]string{
		"ru": "стресс сегодня выше обычного: в середине дня пульс в покое был намного выше, чем всегда, потом он успокоился",
		"en": "stress today is above the usual: in the middle of the day the pulse at rest was much higher than usual, then it settled",
		"sr": "stres je danas iznad uobičajenog: sredinom dana je puls u miru bio mnogo viši nego inače, a zatim se smirio",
	} {
		stressed := m
		stressed.Stress = &Stress{Hour: 12, Strong: true, Settled: true}
		if in, ok := Build(stressed, calm, lang, name); !ok || in.Story[0] != want {
			t.Errorf("stress in %s: %v %q", lang, ok, in.Story)
		}
	}
	if got := stressStory(Stress{Hour: 19}, "en"); got != "stress today is above the usual: in the evening the pulse at rest was higher than usual" {
		t.Errorf("mild stress: %q", got)
	}
	m.Facts = []Fact{{Metric: "night_hr", Value: 51, Usual: 55, Importance: 3, Notable: true}}
	m.Story = Story{}
	if in, ok := Build(m, calm, "en", name); !ok || in.Main == nil {
		t.Error("a notable fact alone is worth a card")
	}
}

func TestStory(t *testing.T) {
	sleep := func(hours ...float64) map[int]float64 {
		out := map[int]float64{}
		for ago, h := range hours {
			if h > 0 {
				out[ago] = h
			}
		}
		return out
	}
	tennis := []Workout{{Name: "Tennis", Minutes: 90}}
	played := func(ago ...int) (out []PastWorkout) {
		for _, d := range ago {
			out = append(out, PastWorkout{Name: "Tennis", DaysAgo: d})
		}
		return out
	}
	for _, c := range []struct {
		name string
		m    Material
		want []string
	}{
		{"nothing", Material{Story: Story{Nights: sleep(7.5, 7.5)}}, nil},
		{"weekly", Material{Workouts: tennis, Story: Story{Workouts: played(7)}}, []string{"tennis for the second week in a row, again on Tuesday"}},
		{"many weeks", Material{Workouts: tennis, Story: Story{Workouts: played(7, 14)}}, []string{"tennis for the third week in a row, again on Tuesday"}},
		{"back", Material{Workouts: tennis, Story: Story{Workouts: played(30)}}, []string{"tennis: before that there was a break of 4 weeks, it came back today"}},
		{"long after", Material{Workouts: tennis, Story: Story{Workouts: played(3, 5), Nights: sleep(0, 7.5, 9, 7.5, 9)}},
			[]string{"tennis: after each of the last 2 times the night was long"}},
		{"pulse", Material{Workouts: []Workout{{Name: "Tennis", HR: ptr(150.0), UsualHR: ptr(130.0)}}}, []string{"tennis: the pulse was much higher than usual"}},
		{"second very short", Material{Story: Story{Nights: sleep(5, 7.5, 7.5, 5.5)}}, []string{"the second very short night within a week, the previous one was on Saturday"}},
		{"three very short", Material{Story: Story{Nights: sleep(5, 7.5, 5, 5, 7.5)}}, nil},
		{"debt unknown", Material{Decision: Decision{Kind: "bed"}, Story: Story{Nights: sleep(7.5, 0, 5.5)}}, nil},
		{"streak", Material{Story: Story{Nights: sleep(6.5, 6.5, 6.5, 7.5)}}, []string{"short nights in a row: 3"}},
		{"after short", Material{Story: Story{Nights: sleep(7.5, 6.5, 6.5, 7.5)}}, []string{"before last night there were 2 short ones in a row, this one at last is not short"}},
		{"debt", Material{Decision: Decision{Kind: "bed"}, Story: Story{Nights: sleep(7.5, 5.5, 7.5)}}, []string{"on Monday the night was very short, and there has been no long one since"}},
		{"advice helped", Material{Story: Story{Yesterday: "bed", Nights: sleep(7.5, 6.6, 7.5)}}, []string{"yesterday's advice was an early night, but the bedtime is not known; this night was clearly longer than the one before"}},
		{"sport and night", Material{Story: Story{Workouts: played(1), Nights: sleep(8.5, 7.5)}}, []string{"yesterday there was tennis, and the night after it was long"}},
		{"unfinished night", Material{NightPartial: true, Story: Story{Nights: sleep(5, 6.5, 6.5)}}, nil},
		{"felt", Material{Answers: []Answer{{DaysAgo: 0, Answer: "great"}, {DaysAgo: 1, Answer: "meh"}}}, []string{"felt yesterday: so-so, today: great"}},
	} {
		c.m.Date, c.m.Facts = "2026-06-30", []Fact{{Metric: "sleep", Usual: 7.5}}
		if got := words["en"].story(c.m, "en", func(s string) string { return s }); !slices.Equal(storyTexts(got, maxStory), c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	long := Material{Date: "2026-06-30", Facts: []Fact{{Metric: "sleep", Usual: 7.5}}, Story: Story{Nights: map[int]float64{0: 9, 20: 9.1}}}
	if got := words["en"].story(long, "en", name); len(got) != 0 {
		t.Errorf("a span of unknown nights: %q", got)
	}
	for d := 1; d < 19; d++ { // one of the twenty stays unknown
		long.Story.Nights[d] = 7.5
	}
	for lang, want := range map[string]string{"en": "since 10 June", "ru": "с 10 июня", "sr": "od 10. juna"} {
		if got := words[lang].story(long, lang, name); len(got) != 1 || !strings.HasSuffix(got[0].text, want) {
			t.Errorf("%s: %q", lang, got)
		}
	}
	for lang, w := range stories {
		if strings.Contains(fmt.Sprintf("%#v", w), `""`) {
			t.Errorf("%s: an empty phrase", lang)
		}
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

// Once the person has been up for hours, the card is about the day, not the night.
func TestBuildDaytime(t *testing.T) {
	long := Fact{Metric: "sleep", Value: 9, Usual: 7.5, Importance: 3, Notable: true}
	short := Fact{Metric: "sleep", Value: 4.5, Usual: 7.5, Importance: 4, Notable: true, Worse: true}
	load := Fact{Metric: "load", Value: 61, Usual: 62}
	strong := Fact{Metric: "energy", Value: 77, Usual: 67, Importance: 2.2, Notable: true}
	weak := Fact{Metric: "energy", Value: 20, Usual: 50, Importance: 3, Notable: true, Worse: true}
	build := func(kind string, hour int, daytime bool, facts ...Fact) (Input, bool) {
		return Build(Material{Date: "2026-06-30", Hour: hour, Daytime: daytime, Decision: Decision{Kind: kind}, Facts: facts,
			Story: Story{Nights: map[int]float64{0: facts[0].Value, 1: 6, 2: 7.5}, Yesterday: "recover_sleep"}}, conclusion.Brief{Kind: kind}, "en", name)
	}
	ids := func(in Input) (out []string) {
		for _, f := range in.Items() {
			out = append(out, f.ID)
		}
		return out
	}
	if in, _ := build("usual", 9, false, long, load); in.Main == nil || in.Main.ID != "sleep" || len(in.Story) == 0 {
		t.Errorf("the morning tells of the night: %+v", in)
	}
	in, ok := build("usual", 17, true, long, load, strong)
	if !ok || !in.Daytime || in.Main.ID != "energy" || slices.Contains(ids(in), "sleep") ||
		!slices.Equal(in.Story, []string{dayLines["en"].load[0], dayLines["en"].energy[1]}) {
		t.Errorf("an ordinary day: %v %+v", ok, in)
	}
	if _, ok := build("usual", 14, true, long, load); ok {
		t.Error("a day without news needs no card of its own")
	}
	if _, ok := build("usual", 14, true, long, Fact{Metric: "load", Value: 20, Usual: 40, Held: "day_goes_on"}); ok {
		t.Error("little movement judged before the evening")
	}
	if in, ok := build("calm", 19, true, long, Fact{Metric: "load", Value: 20, Usual: 40}); !ok || in.Story[0] != dayLines["en"].load[-1] {
		t.Errorf("little movement by the evening: %v %+v", ok, in)
	}
	if in, _ := build("low", 16, true, short, weak); in.Takeaway != takeaways["en"].shortAndWeak || !slices.Contains(ids(in), "sleep") {
		t.Errorf("a short night explains little energy: %+v", in)
	}
	if in, _ := build("bed", 19, true, short, load); in.Main == nil || in.Main.ID != "sleep" || len(in.Story) != 0 {
		t.Errorf("a short night explains the advice: %+v", in)
	}
	if in, _ := build("easy", 14, true, long, Fact{Metric: "recovery", Value: 40, Usual: 70, Worse: true, Notable: true, Importance: 3}); len(in.Story) != 0 || !slices.Equal(ids(in), []string{"recovery"}) {
		t.Errorf("a long night explains no easy day: %+v", in)
	}
	weekSleep, before := 6.0, 7.5
	short.Week, short.WeekBefore, short.WeekImportance = &weekSleep, &before, 2
	for day := 28; day <= 30; day++ { // the subjects take turns by the date
		in, _ := Build(Material{Date: fmt.Sprintf("2026-06-%d", day), Hour: 16, Daytime: true, Decision: Decision{Kind: "usual"}, Facts: []Fact{short, weak, load}},
			conclusion.Brief{Kind: "usual"}, "en", name)
		if !slices.Equal(in.Story, []string{dayLines["en"].load[0], dayLines["en"].energy[-1]}) {
			t.Errorf("day %d tells of the nights: %v", day, in.Story)
		}
	}
	if in, ok := Build(Material{Date: "2026-06-30", Hour: 16, Daytime: true, Decision: Decision{Kind: "usual"}, Facts: []Fact{long, load},
		Workouts: []Workout{{Name: "Tennis", Minutes: 60}}}, conclusion.Brief{Kind: "usual"}, "en", name); !ok || len(in.Workouts) != 1 {
		t.Errorf("a workout is news of the day: %v %+v", ok, in)
	}
	for lang, w := range dayLines {
		if len(w.load) != 3 || len(w.energy) != 3 {
			t.Errorf("%s: lines of the day are missing", lang)
		}
	}
}
