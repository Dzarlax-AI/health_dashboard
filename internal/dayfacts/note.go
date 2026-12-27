package dayfacts

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// A note is the short text under one block: the night, the recovery, the energy or
// one workout. It says what the numbers of the block do not.

// noteFacts are the measures a note speaks of, its own first.
var noteFacts = map[string][]string{
	"sleep":    {"sleep"},
	"recovery": {"recovery", "night_hr", "night_hrv", "sleep"},
	"energy":   {"energy", "load", "steps", "sleep"},
}

// noteStory says which links with the days before each note may tell. The nights
// belong to the sleep note alone, so that three blocks do not say one thing.
var noteStory = map[string][]string{
	"sleep":    {aboutAfter, aboutNight},
	"recovery": {aboutFelt, aboutNight},
	"energy":   {aboutSport, aboutFelt},
}

type noteWords struct {
	usualRun, longer, shorter                          string // the night
	longest, shortest, farthest, muchLonger, muchShort string // one workout
	faster, slower, pulseUp, pulseDown                 string
	nightShort, nightLong                              string
	calmStart, highEarly, highMiddle, highLate, fell   string // the pulse through a workout
}

var noteLines = map[string]noteWords{
	"ru": {
		usualRun: "ночей обычной длины подряд: %d", longer: "ночь заметно длиннее предыдущей", shorter: "ночь заметно короче предыдущей",
		longest: "дольше любого из последних занятий этого вида, а их было %d", shortest: "короче любого из последних занятий этого вида, а их было %d",
		farthest:   "дистанция больше, чем на любом из последних занятий этого вида, а их было %d",
		muchLonger: "заметно дольше обычного", muchShort: "заметно короче обычного",
		faster: "темп быстрее обычного", slower: "темп медленнее обычного", pulseUp: "пульс выше, чем обычно на таких занятиях", pulseDown: "пульс ниже, чем обычно на таких занятиях",
		nightShort: "ночь перед этим была короткой", nightLong: "ночь перед этим была длинной",
		calmStart: "начало было спокойным, пульс вырос позже", highEarly: "пульс был выше всего в начале", highMiddle: "пульс был выше всего в середине", highLate: "пульс был выше всего ближе к концу",
		fell: "после этого пульс быстро снизился",
	},
	"en": {
		usualRun: "nights of the usual length in a row: %d", longer: "the night was clearly longer than the one before", shorter: "the night was clearly shorter than the one before",
		longest: "longer than any of the last sessions of this kind, and there were %d", shortest: "shorter than any of the last sessions of this kind, and there were %d",
		farthest:   "a longer distance than in any of the last sessions of this kind, and there were %d",
		muchLonger: "clearly longer than usual", muchShort: "clearly shorter than usual",
		faster: "a faster pace than usual", slower: "a slower pace than usual", pulseUp: "a higher pulse than usual for this kind", pulseDown: "a lower pulse than usual for this kind",
		nightShort: "the night before it was short", nightLong: "the night before it was long",
		calmStart: "the start was calm, the pulse rose later", highEarly: "the pulse was highest at the start", highMiddle: "the pulse was highest in the middle", highLate: "the pulse was highest towards the end",
		fell: "after that the pulse came down quickly",
	},
	"sr": {
		usualRun: "noći uobičajene dužine zaredom: %d", longer: "noć je bila primetno duža od prethodne", shorter: "noć je bila primetno kraća od prethodne",
		longest: "duže od svakog od poslednjih treninga ove vrste, a bilo ih je %d", shortest: "kraće od svakog od poslednjih treninga ove vrste, a bilo ih je %d",
		farthest:   "veća razdaljina nego na bilo kom od poslednjih treninga ove vrste, a bilo ih je %d",
		muchLonger: "primetno duže nego obično", muchShort: "primetno kraće nego obično",
		faster: "brži tempo nego obično", slower: "sporiji tempo nego obično", pulseUp: "puls viši nego obično na takvim treninzima", pulseDown: "puls niži nego obično na takvim treninzima",
		nightShort: "noć pre toga je bila kratka", nightLong: "noć pre toga je bila duga",
		calmStart: "početak je bio miran, puls je porastao kasnije", highEarly: "puls je bio najviši na početku", highMiddle: "puls je bio najviši u sredini", highLate: "puls je bio najviši pred kraj",
		fell: "posle toga je puls brzo pao",
	},
}

// BuildNote is what the writer of the note of a section sees; ok is false when the
// section has nothing to tell beyond its numbers.
func BuildNote(m Material, lang, section string, workoutName func(string) string) (Input, bool) {
	l, w := words[lang], noteLines[lang]
	if l == nil || noteFacts[section] == nil || section == "sleep" && m.NightPartial {
		return Input{}, false
	}
	m = withoutSportSteps(m)
	in := Input{Part: m.Decision.Part, DayFinished: m.Hour >= finishedHour,
		Decision: DecisionItem{ActiveRestriction: len(m.Decision.Restrictions) > 0}}
	notable, usual := false, 0.0
	for _, metric := range noteFacts[section] {
		for _, f := range m.Facts {
			if f.Metric != metric || metric == "sleep" && m.NightPartial {
				continue
			}
			item := l.item(f, lang)
			in.Other = append(in.Other, item)
			switch section {
			case "sleep":
				notable = notable || f.Notable || item.Side != 0 && item.Note == ""
			case "recovery":
				// The pulse is what this note adds: the score is on the block and
				// the length of the night has its own note.
				notable = notable || strings.HasPrefix(metric, "night_") && item.Note == "" && (f.Notable || item.Side != 0)
			default:
				notable = notable || metric != "sleep" && f.Notable || metric == noteFacts[section][0] && item.Side != 0 && item.Note == ""
			}
			if metric == "sleep" {
				usual = f.Usual
			}
		}
	}
	if len(in.Other) == 0 || in.Other[0].ID != noteFacts[section][0] {
		return Input{}, false // the section has no measure of its own yet
	}
	in.Story = storyTexts(l.story(m, lang, workoutName), maxStory, noteStory[section]...)
	if section == "sleep" && len(in.Story) == 0 {
		in.Story = usualNight(m.Story.Nights, usual, w)
	}
	if section == "energy" {
		for _, t := range m.Workouts {
			notable = notable || t.Name != "Walking"
			in.Workouts = append(in.Workouts, l.workout(t, workoutName(t.Name), lang))
		}
	}
	if section == "sleep" || section == "recovery" {
		in.Free = true
		in.Takeaway, in.Load = nightTakeaway(m, section, lang)
		in.Nights = l.nights(m)
		if section == "sleep" { // the conclusion rests on it
			for _, f := range m.Facts {
				if f.Metric == "night_hr" {
					in.Other = append(in.Other, l.item(f, lang))
				}
			}
		}
		for i, f := range in.Other {
			for _, fact := range m.Facts {
				if fact.Metric == f.ID && fact.Week != nil {
					in.Other[i].Week = l.value(f.ID, *fact.Week, lang)
				}
			}
		}
		for _, w := range m.Story.Workouts {
			if w.DaysAgo >= 1 && w.DaysAgo <= 2 && w.Name != "Walking" {
				in.Sports = append(in.Sports, workoutName(w.Name)+": "+l.ago(w.DaysAgo))
			}
		}
		for _, a := range m.Answers {
			// Only an answer that speaks against the night adds something to it.
			poor := a.Answer == "sick" || a.Answer == "meh"
			if felt := l.felt[a.Answer]; felt != "" && a.DaysAgo == 0 && poor == (in.Load <= 0) {
				in.Answers = append(in.Answers, AnswerItem{When: l.ago(a.DaysAgo), Words: felt})
			}
		}
	}
	return in, notable || len(in.Story) > 0
}

// usualNight tells of a night without a story of its own.
func usualNight(nights map[int]float64, usual float64, w noteWords) []string {
	last, ok := nights[0]
	if !ok || usual <= 0 {
		return nil
	}
	run := 0
	for v, ok := last, true; ok && math.Abs(v-usual) < nightApart/2; v, ok = nights[run] {
		run++
	}
	before, known := nights[1]
	switch {
	case run >= 3:
		return []string{fmt.Sprintf(w.usualRun, run)}
	case known && last-before >= nightApart:
		return []string{w.longer}
	case known && before-last >= nightApart:
		return []string{w.shorter}
	}
	return nil
}

// Meaning is what a text of the day depends on: without the numbers, which change with every
// sync while the text stays true.
// The order is left out: facts are ranked anew as the day goes on.
func (in Input) Meaning() string { return in.meaning(false) }

// CardMeaning is Meaning for the card of the day, where facts that do not stand out
// come and go.
func (in Input) CardMeaning() string { return in.meaning(true) }

func (in Input) meaning(notableOnly bool) string {
	type fact struct {
		ID      string
		Side    int
		Off     int
		Notable bool
		Note    string
	}
	var facts []fact
	for _, f := range in.Items() {
		if f.Notable || !notableOnly {
			facts = append(facts, fact{f.ID, f.Side, f.Off, f.Notable, f.Note})
		}
	}
	slices.SortFunc(facts, func(a, b fact) int { return strings.Compare(a.ID, b.ID) })
	var sports []string
	for _, w := range in.Workouts {
		sports = append(sports, w.Name)
	}
	key := []any{in.Part, in.DayFinished, facts, in.Story, sports, in.Decision.ActiveRestriction}
	if in.Takeaway != "" {
		key = append(key, in.Takeaway)
	}
	if in.Free { // its text holds the values
		key = append(key, in.Nights, in.Answers, in.Sports)
		for _, f := range facts {
			if f.ID == "sleep" || strings.HasPrefix(f.ID, "night_") {
				i := slices.IndexFunc(in.Items(), func(x Item) bool { return x.ID == f.ID })
				key = append(key, in.Items()[i].Value, in.Items()[i].Usual, in.Items()[i].Week)
			}
		}
	}
	raw, _ := json.Marshal(key)
	return string(raw)
}

// PastSession is an earlier session of the same sport.
type PastSession struct {
	DaysAgo int
	Minutes float64
	HR, KM  *float64
	KCal    *float64
}

const (
	sessionsUsual = 5    // the sessions the usual is taken from, at least 3
	sessionsBest  = 5    // to be the longest, among at least so many
	sessionLonger = 0.25 // the share of the usual length worth telling
	sportBest     = 4    // a sport is not played daily: fewer sessions and a smaller
	sportLonger   = 0.1  // difference make the longest one
	pulseFell     = 25.0 // beats lost within three minutes that make a quick fall
	sessionPace   = 0.07
	sessionPulse  = 8.0
	nightsUsual   = 7
)

// covers names the kinds whose aim is to cover a distance. Only there do a pace and
// a distance say anything: on a court they are a by-product of the game.
var covers = map[string]bool{"Walking": true, "Hiking": true, "Outdoor Run": true, "Indoor Run": true, "Outdoor Cycling": true,
	"Indoor Cycling": true, "Hand Cycling": true, "Swimming": true, "Rowing": true, "Cross Country Skiing": true,
	"Wheelchair Walk Pace": true, "Wheelchair Run Pace": true}

// still names the kinds in which nobody looks for a hard stretch.
var still = map[string]bool{"Yoga": true, "Pilates": true, "Barre": true, "Flexibility": true, "Mind and Body": true, "Mind And Body": true, "Tai Chi": true,
	"Cooldown": true, "Preparation And Recovery": true, "Transition": true, "Fishing": true, "Walking": true}

// PulseShape is how the pulse went through a workout (workout_pulse_shape_v1).
// PeakAt is where it stood highest, as a share of the workout, nil when it was
// even; Fell is how many beats it lost soon after.
type PulseShape struct {
	CalmStart    bool
	PeakAt, Fell *float64
}

// PulseKey is what a note would tell of the pulse, "" for nothing: a written note
// is out of date when it changes, not with every new reading.
func PulseKey(name string, p *PulseShape) string {
	return strings.Join(noteLines["en"].pulseShape(name, p), "; ")
}

func (w noteWords) pulseShape(name string, p *PulseShape) []string {
	if p == nil || still[name] {
		return nil
	}
	var out []string
	if p.CalmStart {
		out = append(out, w.calmStart)
	}
	if p.PeakAt == nil {
		return out
	}
	switch {
	case *p.PeakAt < 1.0/3:
		out = append(out, w.highEarly)
	case *p.PeakAt < 2.0/3:
		out = append(out, w.highMiddle)
	default:
		out = append(out, w.highLate)
	}
	if p.Fell != nil && *p.Fell >= pulseFell {
		out = append(out, w.fell)
	}
	return out
}

// BuildSession is what the writer of the note of one workout sees. past holds the
// earlier sessions of the sport, the newest first; shape is nil without dense
// readings of the pulse; nights are the hours of sleep
// by days before that day. ok is false for a session like the others.
func BuildSession(date string, s Workout, past []PastSession, shape *PulseShape, nights map[int]float64, lang, label string) (Input, bool) {
	l, w := words[lang], noteLines[lang]
	day, err := time.Parse("2006-01-02", date)
	if l == nil || err != nil {
		return Input{}, false
	}
	var story []string
	if s.Name != "Walking" {
		var before []int
		for _, p := range past {
			if p.DaysAgo > 0 && !slices.Contains(before, p.DaysAgo) {
				before = append(before, p.DaysAgo)
			}
		}
		story = l.habit(stories[lang], day, strings.ToLower(label), before, lang, stories[lang].on(day))
	}
	recent := past[:min(len(past), sessionsUsual)]
	minutes := func(p PastSession) *float64 { return &p.Minutes }
	distance := func(p PastSession) *float64 { return p.KM }
	pace := func(p PastSession) *float64 {
		if !covers[s.Name] || p.KM == nil || *p.KM <= 0 || p.Minutes <= 0 {
			return nil
		}
		v := *p.KM / p.Minutes
		return &v
	}
	this := PastSession{Minutes: s.Minutes, HR: s.HR, KM: s.KM}
	if usual := meanOf(recent, minutes); usual != nil {
		more, less := s.Minutes >= *usual*(1+sessionLonger), s.Minutes <= *usual*(1-sessionLonger)
		best, least := ahead(this, past, minutes, 1), ahead(this, past, minutes, -1)
		switch {
		case more && best >= sessionsBest:
			story = append(story, fmt.Sprintf(w.longest, best))
		case s.Name != "Walking" && best >= sportBest && s.Minutes >= *usual*(1+sportLonger):
			story = append(story, fmt.Sprintf(w.longest, best))
		case less && least >= sessionsBest:
			story = append(story, fmt.Sprintf(w.shortest, least))
		case more:
			story = append(story, w.muchLonger)
		case less:
			story = append(story, w.muchShort)
		}
		if km := meanOf(recent, distance); km != nil && covers[s.Name] && !more && s.KM != nil && *s.KM >= *km*(1+sessionLonger) {
			if n := ahead(this, past, distance, 1); n >= sessionsBest {
				story = append(story, fmt.Sprintf(w.farthest, n))
			}
		}
	}
	if usual, now := meanOf(recent, pace), pace(this); usual != nil && now != nil {
		switch {
		case *now >= *usual*(1+sessionPace):
			story = append(story, w.faster)
		case *now <= *usual*(1-sessionPace):
			story = append(story, w.slower)
		}
	}
	if usual := meanOf(recent, func(p PastSession) *float64 { return p.HR }); usual != nil && s.HR != nil {
		switch {
		case *s.HR >= *usual+sessionPulse:
			story = append(story, w.pulseUp)
		case *s.HR <= *usual-sessionPulse:
			story = append(story, w.pulseDown)
		}
	}
	story = append(story, w.pulseShape(s.Name, shape)...)
	if len(story) == 0 {
		return Input{}, false
	}
	if s.Name != "Walking" {
		if line := nightBefore(nights, w); line != "" {
			story = append(story, line)
		}
	}
	measures := l.measures(s, past, lang)
	takeaway, load := sessionTakeaway(measures, lang)
	return Input{Story: story, Takeaway: takeaway, Load: load, Free: true, Measures: measures, Walk: s.Name == "Walking", Workouts: []WorkoutItem{{Name: label, Duration: whole(s.Minutes) + " " + l.minute}}}, true
}

func nightBefore(nights map[int]float64, w noteWords) string {
	last, ok := nights[0]
	var all []float64
	for ago, v := range nights {
		if ago > 0 {
			all = append(all, v)
		}
	}
	if !ok || len(all) < nightsUsual {
		return ""
	}
	slices.Sort(all)
	switch usual := all[len(all)/2]; {
	case last <= usual-nightApart:
		return w.nightShort
	case last >= usual+nightApart:
		return w.nightLong
	}
	return ""
}

// ahead counts the latest sessions in a row this one exceeds (sign 1) or stays below.
func ahead(this PastSession, past []PastSession, of func(PastSession) *float64, sign float64) int {
	now := of(this)
	for i, p := range past {
		if v := of(p); now == nil || v == nil || (*now-*v)*sign <= 0 {
			return i
		}
	}
	return len(past)
}

// meanOf is the usual value by the rule of workout_usual_v1: at least three
// sessions of the list have their own.
func meanOf(list []PastSession, of func(PastSession) *float64) *float64 {
	sum, n := 0.0, 0
	for _, p := range list {
		if v := of(p); v != nil {
			sum, n = sum+*v, n+1
		}
	}
	if n < 3 {
		return nil
	}
	sum /= float64(n)
	return &sum
}
