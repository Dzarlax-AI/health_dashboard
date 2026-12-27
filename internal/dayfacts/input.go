package dayfacts

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"health-receiver/internal/conclusion"
)

// maxOther bounds the facts beside the main one.
const maxOther = 4

// finishedHour is the hour from which the day's totals may be judged.
const finishedHour = 21

// unusualPulse is how far, in beats, the mean pulse of a workout must be from
// the usual one of the same sport to be worth telling.
const unusualPulse = 15

// Input is what the author of the card sees. Every number in it is a ready
// string: the writer copies, it never formats or computes.
type Input struct {
	Time        string   `json:"time"`
	Part        string   `json:"part"`
	DayFinished bool     `json:"day_finished"`
	Main        *Item    `json:"main,omitempty"`
	Other       []Item   `json:"other,omitempty"`
	Story       []string `json:"story,omitempty"`
	// Takeaway is what the day comes to, empty when the data show no honest one.
	Takeaway string        `json:"takeaway,omitempty"`
	Workouts []WorkoutItem `json:"workouts,omitempty"`
	Answers  []AnswerItem  `json:"answers,omitempty"`
	Decision DecisionItem  `json:"decision"`
	// Measures are the numbers of the workout a note is about. Only such a note
	// may hold numbers.
	Measures []Measure `json:"measures,omitempty"`
	Walk     bool      `json:"-"` // a walk has less to tell
	// Load is the direction of the takeaway of a workout: 1 harder, -1 easier.
	Load int `json:"-"`
	// Nights are the lengths of the latest nights, the newest first, and Sports the
	// workouts of the last two days: what a note of the night may be tied to.
	Nights []string `json:"nights,omitempty"`
	Sports []string `json:"sports,omitempty"`
	// Free marks a note that may hold numbers and name likely causes: the checks
	// guard its truth, not its wording.
	Free bool `json:"-"`
	// Gender is the grammatical gender the reader chose, empty when unknown.
	Gender string `json:"-"`
	// Said are the cards of the last days, so that the writer does not repeat them.
	Said []string `json:"said,omitempty"`

	// Kind is the conclusion of the day, for the local checks only.
	Kind string `json:"-"`
	// Daytime: the last night may be told only if the input itself speaks of nights.
	Daytime bool `json:"-"`
}

// Item is one fact. ID is the metric.
type Item struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Value   string `json:"value"`
	Usual   string `json:"usual"`
	Place   string `json:"place,omitempty"`
	Week    string `json:"mean_of_last_7_days,omitempty"` // in the notes only
	Note    string `json:"note,omitempty"`
	Notable bool   `json:"-"`
	// Side is where the value stands against the usual one: -1, 0 (near it) or 1.
	Side int `json:"-"`
	// Off is the bare sign of the difference from the usual.
	Off int `json:"-"`
}

type WorkoutItem struct {
	Name         string `json:"name"`
	Duration     string `json:"duration"`
	HeartRate    string `json:"mean_pulse,omitempty"`
	Distance     string `json:"distance,omitempty"`
	UsualMinutes string `json:"usual_duration,omitempty"`
	UsualHR      string `json:"usual_pulse,omitempty"`
}

type AnswerItem struct {
	When  string `json:"when"`
	Words string `json:"felt"`
}

// DecisionItem is what the server has decided. Restricted: the action is about
// the restriction and stays verbatim. ActiveRestriction: something is to be
// spared today, whatever the action says.
type DecisionItem struct {
	Conclusion      string   `json:"conclusion"`
	Reasons         []string `json:"reasons,omitempty"`
	Action          string   `json:"action"`
	Restricted      bool     `json:"restricted"`
	TrainingAllowed bool     `json:"training_allowed"`

	ActiveRestriction bool `json:"active_restriction,omitempty"`
}

// withoutSportSteps leaves the steps out when only a workout makes them many: the
// steps of a match are not walking on top of it. Many steps beside the workout,
// and a day of few steps, stay.
func withoutSportSteps(m Material) Material {
	if m.SportSteps > 0 {
		m.Facts = slices.DeleteFunc(slices.Clone(m.Facts), func(f Fact) bool {
			return f.Metric == "steps" && f.Value > f.Usual && f.Value-m.SportSteps <= 1.1*f.Usual
		})
	}
	return m
}

// Build turns the day into the writer's input; ok is false when there is nothing
// to say: an ordinary day without a notable fact, a link with the days before,
// a shift of the week or a night to compare.
func Build(m Material, b conclusion.Brief, lang string, workoutName func(string) string) (Input, bool) {
	l, ok := words[lang]
	if !ok {
		return Input{}, false
	}
	m = withoutToldNight(withoutSportSteps(m))
	restriction := b.Restricted || len(m.Decision.Restrictions) > 0
	in := Input{
		Time: fmt.Sprintf("%02d:%02d", m.Hour, m.Minute), Part: m.Decision.Part, DayFinished: m.Hour >= finishedHour,
		Kind: b.Kind, Daytime: m.Daytime,
		Decision: DecisionItem{Conclusion: b.Conclusion, Reasons: b.Reasons, Action: b.Action, Restricted: b.Restricted,
			TrainingAllowed: b.Kind == "room" && !restriction, ActiveRestriction: restriction},
	}
	main := -1
	for i, f := range m.Facts {
		if f.Notable {
			main = i
			item := l.item(f, lang)
			in.Main = &item
			break
		}
	}
	// Notable facts first, then those worth mentioning as context.
	for _, notable := range []bool{true, false} {
		for i, f := range m.Facts {
			if i != main && f.Notable == notable && f.Importance > 0 && len(in.Other) < maxOther {
				in.Other = append(in.Other, l.item(f, lang))
			}
		}
	}
	lines := l.story(m, lang, workoutName)
	if m.Daytime {
		lines = withoutNightLines(lines)
	}
	in.Story = storyTexts(lines, maxStory)
	if len(in.Story) == 0 && m.Daytime && aboutSleep[b.Kind] {
		in.Story = l.ordinaryDay(m, lang)
	}
	if len(in.Story) == 0 && (b.Kind == "calm" || b.Kind == "usual" || b.Kind == "quiet") {
		// An ordinary day still gets a text of its own when anything can be told.
		in.Story = l.quietStory(m, lang)
		if len(in.Story) == 0 && in.Main == nil && !(m.Daytime && len(m.Workouts) > 0) {
			return Input{}, false
		}
		// Weak findings would only draw the writer away from it: a slightly low
		// variability is no news, and its name reads as praise.
		in.Other = slices.DeleteFunc(in.Other, func(f Item) bool {
			return !f.Notable && (f.ID == "night_hrv" || f.ID == "recovery")
		})
	}
	if m.Daytime && in.Main == nil && len(in.Story) == 0 && len(b.Reasons) == 0 && len(m.Workouts) == 0 {
		return Input{}, false // only the night had news, and it is told
	}
	in.Takeaway = l.takeaway(m, in.Story, lang)
	for _, w := range m.Workouts {
		in.Workouts = append(in.Workouts, l.workout(w, workoutName(w.Name), lang))
	}
	for _, a := range m.Answers {
		if felt := l.felt[a.Answer]; felt != "" {
			in.Answers = append(in.Answers, AnswerItem{When: l.ago(a.DaysAgo), Words: felt})
		}
	}
	return in, true
}

func (l *languageWords) workout(w Workout, name, lang string) WorkoutItem {
	item := WorkoutItem{Name: name, Duration: l.duration(w.Minutes)}
	if w.HR != nil {
		item.HeartRate = whole(*w.HR) + " " + l.bpm
	}
	if w.KM != nil && *w.KM > 0 && covers[w.Name] {
		km := strconv.FormatFloat(math.Round(*w.KM*10)/10, 'f', -1, 64)
		if lang != "en" {
			km = strings.Replace(km, ".", ",", 1)
		}
		item.Distance = km + " " + l.km
	}
	if w.UsualMinutes != nil {
		item.UsualMinutes = l.duration(*w.UsualMinutes)
	}
	if w.UsualHR != nil {
		item.UsualHR = whole(*w.UsualHR) + " " + l.bpm
	}
	return item
}

// Items are the facts of the input, the main one first.
func (in Input) Items() []Item {
	var out []Item
	if in.Main != nil {
		out = append(out, *in.Main)
	}
	return append(out, in.Other...)
}

// Strings lists every display string of the input.
func (in Input) Strings() []string {
	out := []string{in.Time, in.Decision.Conclusion, in.Decision.Action}
	out = append(out, in.Decision.Reasons...)
	for _, f := range in.Items() {
		out = append(out, f.Label, f.Value, f.Usual, f.Place, f.Week, f.Note)
	}
	out = append(append(out, in.Story...), in.Takeaway)
	for _, w := range in.Workouts {
		out = append(out, w.Name, w.Duration, w.HeartRate, w.Distance, w.UsualMinutes, w.UsualHR)
	}
	out = append(append(out, in.Nights...), in.Sports...)
	for _, m := range in.Measures {
		out = append(out, append(m.Values(), m.Before)...)
	}
	for _, a := range in.Answers {
		out = append(out, a.When, a.Words)
	}
	return out
}

// Numbers is every number a text about this input may hold.
func (in Input) Numbers(lang string) NumberSet {
	// The week the means cover and the top of the two scales.
	set := NumberSet{{Value: "7", Unit: UnitDays}: true, {Value: "100"}: true}
	for _, s := range in.Strings() {
		for _, n := range Numbers(s, lang) {
			set[n] = true
		}
	}
	return set
}

type languageWords struct {
	labels                  map[string]string
	hour, minute, bpm, ms   string
	km, kcal, outOf         string
	lowest, highest         string
	shortest, longest       string
	days                    [3]string // 1, 2-4, 5+
	steps                   [3]string
	weeks                   [3]string
	felt                    map[string]string
	today, yesterday, older string // older takes the count and the word for days
	ago                     func(int) string
	notes                   map[string]string
}

var words = buildWords()

func buildWords() map[string]*languageWords {
	out := map[string]*languageWords{
		"ru": {
			labels: map[string]string{"sleep": "сон этой ночью", "recovery": "восстановление за ночь", "night_hr": "ночной пульс",
				"night_hrv": "вариабельность пульса ночью", "steps": "шаги к этому часу (обычное — к этому же часу)",
				"load": "нагрузка к этому часу (обычное — к этому же часу)", "energy": "энергия сейчас (обычное — в этот же час)"},
			hour: "ч", minute: "мин", bpm: "уд/мин", ms: "мс", km: "км", kcal: "ккал", outOf: "из",
			lowest: "самое низкое за", highest: "самое высокое за", shortest: "самый короткий сон за", longest: "самый долгий сон за",
			days: [3]string{"день", "дня", "дней"}, steps: [3]string{"шаг", "шага", "шагов"}, weeks: [3]string{"неделю", "недели", "недель"},
			felt:  map[string]string{"great": "отлично", "ok": "нормально", "meh": "так себе", "sick": "нездоровится"},
			today: "сегодня", yesterday: "вчера", older: "%d %s назад",
			notes: map[string]string{"single_sign": "только одна эта ночь, больше ничего это не подтверждает",
				"night_partial": "ночь записана не полностью", "day_goes_on": "день ещё идёт"},
		},
		"en": {
			labels: map[string]string{"sleep": "sleep last night", "recovery": "overnight recovery", "night_hr": "heart rate in sleep",
				"night_hrv": "heart rate variability in sleep", "steps": "steps by this hour (usual is for the same hour)",
				"load": "load by this hour (usual is for the same hour)", "energy": "energy now (usual is for the same hour)"},
			hour: "h", minute: "min", bpm: "bpm", ms: "ms", km: "km", kcal: "kcal", outOf: "out of",
			lowest: "the lowest in", highest: "the highest in", shortest: "the shortest sleep in", longest: "the longest sleep in",
			days: [3]string{"day", "days", "days"}, steps: [3]string{"step", "steps", "steps"}, weeks: [3]string{"week", "weeks", "weeks"},
			felt:  map[string]string{"great": "great", "ok": "fine", "meh": "so-so", "sick": "unwell"},
			today: "today", yesterday: "yesterday", older: "%d %s ago",
			notes: map[string]string{"single_sign": "one night only, nothing else confirms it",
				"night_partial": "the night is not fully recorded", "day_goes_on": "the day is still going"},
		},
		"sr": {
			labels: map[string]string{"sleep": "san noćas", "recovery": "oporavak tokom noći", "night_hr": "noćni puls",
				"night_hrv": "varijabilnost pulsa noću", "steps": "koraci do ovog sata (uobičajeno je do istog sata)",
				"load": "opterećenje do ovog sata (uobičajeno je do istog sata)", "energy": "energija sada (uobičajeno je za isti sat)"},
			hour: "h", minute: "min", bpm: "otk/min", ms: "ms", km: "km", kcal: "kcal", outOf: "od",
			lowest: "najniže za", highest: "najviše za", shortest: "najkraći san za", longest: "najduži san za",
			days: [3]string{"dan", "dana", "dana"}, steps: [3]string{"korak", "koraka", "koraka"}, weeks: [3]string{"nedelju", "nedelje", "nedelja"},
			felt:  map[string]string{"great": "odlično", "ok": "dobro", "meh": "onako", "sick": "loše zdravlje"},
			today: "danas", yesterday: "juče", older: "pre %d %s",
			notes: map[string]string{"single_sign": "samo ova jedna noć, ništa drugo to ne potvrđuje",
				"night_partial": "noć nije cela zabeležena", "day_goes_on": "dan još traje"},
		},
	}
	for lang, l := range out {
		l.ago = func(days int) string {
			switch days {
			case 0:
				return l.today
			case 1:
				return l.yesterday
			}
			return fmt.Sprintf(l.older, days, l.days[plural(days, lang)])
		}
	}
	return out
}

// plural picks the form of a counted word: one, a few, many.
func plural(n int, lang string) int {
	if lang == "en" {
		if n == 1 {
			return 0
		}
		return 2
	}
	switch {
	case n%10 == 1 && n%100 != 11:
		return 0
	case n%10 >= 2 && n%10 <= 4 && (n%100 < 12 || n%100 > 14):
		return 1
	}
	return 2
}

func whole(v float64) string { return strconv.Itoa(int(math.Round(v))) }

func (l *languageWords) duration(minutes float64) string {
	total := int(math.Round(minutes))
	h, m := total/60, total%60
	switch {
	case h == 0:
		return fmt.Sprintf("%d %s", m, l.minute)
	case m == 0:
		return fmt.Sprintf("%d %s", h, l.hour)
	}
	return fmt.Sprintf("%d %s %d %s", h, l.hour, m, l.minute)
}

func (l *languageWords) value(metric string, v float64, lang string) string {
	switch metric {
	case "sleep":
		return l.duration(v * 60)
	case "night_hr":
		return whole(v) + " " + l.bpm
	case "night_hrv":
		return whole(v) + " " + l.ms
	case "steps":
		n := int(math.Round(v/10)) * 10
		s := strconv.Itoa(n)
		if n >= 1000 {
			s = s[:len(s)-3] + " " + s[len(s)-3:]
		}
		return s + " " + l.steps[plural(n, lang)]
	case "load":
		return whole(v) + "%"
	}
	return whole(v) + " " + l.outOf + " 100" // recovery, energy
}

func (l *languageWords) item(f Fact, lang string) Item {
	it := Item{ID: f.Metric, Label: l.labels[f.Metric], Value: l.value(f.Metric, f.Value, lang),
		Usual: l.value(f.Metric, f.Usual, lang), Note: l.notes[f.Held], Notable: f.Notable}
	days, word := f.DaysHighest, l.highest
	if f.Metric == "sleep" {
		word = l.longest
	}
	if f.Value < f.Usual {
		days, word = f.DaysLowest, l.lowest
		if f.Metric == "sleep" {
			word = l.shortest
		}
	}
	switch {
	case f.Value > f.Usual:
		it.Off = 1
	case f.Value < f.Usual:
		it.Off = -1
	}
	switch near := 0.1 * f.Usual; {
	case f.Value > f.Usual+near:
		it.Side = 1
	case f.Value < f.Usual-near:
		it.Side = -1
	}
	if days != nil {
		it.Place = fmt.Sprintf("%s %d %s", word, *days, l.days[plural(*days, lang)])
	}
	return it
}
