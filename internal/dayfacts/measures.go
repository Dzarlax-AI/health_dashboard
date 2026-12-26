package dayfacts

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Measures of one workout, by id.
const (
	MeasureDuration = "duration"
	MeasureEnergy   = "energy"
	MeasurePulse    = "mean_pulse"
	MeasurePeak     = "highest_pulse"
	MeasureDistance = "distance"
	MeasurePace     = "pace"
	MeasureSpeed    = "speed"
)

// Measure is one number of a workout beside the earlier sessions of its kind, as
// ready strings: the note of a workout may repeat them, never compute.
type Measure struct {
	ID     string `json:"measure"`
	This   string `json:"this"`
	Last   string `json:"last_time,omitempty"`
	Before string `json:"range_before,omitempty"`
	Stands string `json:"stands,omitempty"`

	ends []string // of the range, each with its unit
	// side is where the value stands beside the usual one, or beside the last one
	// while there is no usual one: -1, 0 (near it) or 1.
	side     int
	compared bool
}

// Past lists the values of the earlier sessions.
func (m Measure) Past() []string {
	if m.Last == "" {
		return m.ends
	}
	return append([]string{m.Last}, m.ends...)
}

// Values lists every value of the measure on its own.
func (m Measure) Values() []string { return append([]string{m.This}, m.Past()...) }

// storyMonth starts the name of a month: the number beside it is a date.
var storyMonth = regexp.MustCompile(`^(?i:янв|фев|мар[та]|апр|ма[йя]|июн|июл|авг|сен|окт|ноя|дек|jan|feb|mar|apr|ma[yj]|jun|jul|a[uv]g|sep|o[ck]t|nov|de[cz])`)

// StoryCounts lists the counts the story gives: weeks of a break, earlier sessions.
func (in Input) StoryCounts() []string {
	var out []string
	for _, line := range append(slices.Clone(in.Story), in.Takeaway) {
		words := strings.Fields(line)
		for i, word := range words {
			n := strings.Trim(word, ".,;:()")
			if _, err := strconv.Atoi(n); err != nil {
				continue
			}
			if i+1 < len(words) && storyMonth.MatchString(words[i+1]) || i > 0 && storyMonth.MatchString(words[i-1]) {
				continue
			}
			out = append(out, n)
		}
	}
	return out
}

// NoteValues lists every value a published note may hold.
func (in Input) NoteValues() []string {
	out := append(in.MeasureValues(), in.StoryCounts()...)
	if in.Free && len(in.Measures) == 0 {
		for _, f := range in.Items() {
			out = append(out, f.Value, f.Usual, f.Place, f.Week)
		}
		out = append(out, in.Nights...)
	}
	return slices.DeleteFunc(out, func(s string) bool { return s == "" })
}

// MeasureValues lists the values of all measures.
func (in Input) MeasureValues() []string {
	var out []string
	for _, m := range in.Measures {
		out = append(out, m.Values()...)
	}
	return out
}

type standWords struct{ same, more, less, most, least, faster, slower, fastest, slowest string }

var stands = map[string]standWords{
	"ru": {"почти как обычно", "больше обычного", "меньше обычного", "больше, чем в любой прошлый раз", "меньше, чем в любой прошлый раз", "быстрее обычного", "медленнее обычного", "быстрее, чем в любой прошлый раз", "медленнее, чем в любой прошлый раз"},
	"en": {"about as usual", "more than usual", "less than usual", "more than in any earlier session", "less than in any earlier session", "faster than usual", "slower than usual", "faster than in any earlier session", "slower than in any earlier session"},
	"sr": {"skoro kao obično", "više nego obično", "manje nego obično", "više nego ijednom ranije", "manje nego ijednom ranije", "brže nego obično", "sporije nego obično", "brže nego ijednom ranije", "sporije nego ijednom ranije"},
}

// onFoot are the kinds people measure in minutes per kilometre, onWheels in
// kilometres per hour.
var (
	onFoot   = map[string]bool{"Walking": true, "Hiking": true, "Outdoor Run": true, "Indoor Run": true}
	onWheels = map[string]bool{"Outdoor Cycling": true, "Indoor Cycling": true, "Hand Cycling": true}
)

// measures puts the numbers of a session beside those of the latest ones, the
// newest first. near is the difference that still counts as the usual value.
func (l *languageWords) measures(s Workout, past []PastSession, lang string) []Measure {
	past = past[:min(len(past), sessionsUsual)]
	this := PastSession{Minutes: s.Minutes, HR: s.HR, KM: s.KM, KCal: s.KCal}
	decimal := func(v float64) string {
		t := strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
		if lang != "en" {
			t = strings.Replace(t, ".", ",", 1)
		}
		return t
	}
	unit := func(u string) func(float64) (string, string) {
		return func(v float64) (string, string) { return whole(v), " " + u }
	}
	share := func(part float64) func(float64) float64 { return func(usual float64) float64 { return usual * part } }
	perKM := func(p PastSession) *float64 {
		if p.KM == nil || *p.KM <= 0 || p.Minutes <= 0 {
			return nil
		}
		v := p.Minutes / *p.KM
		if v >= 60 {
			return nil
		}
		return &v
	}
	perHour := func(p PastSession) *float64 {
		if p.KM == nil || *p.KM <= 0 || p.Minutes <= 0 {
			return nil
		}
		v := *p.KM / p.Minutes * 60
		return &v
	}
	var out []Measure
	add := func(id string, of func(PastSession) *float64, show func(float64) (string, string), near func(float64) float64) {
		now := of(this)
		if now == nil || *now <= 0 {
			return
		}
		text := func(v float64) string { n, u := show(v); return n + u }
		m := Measure{ID: id, This: text(*now)}
		beside := func(v float64) {
			m.compared = true
			if d := *now - v; math.Abs(d) > near(v) {
				m.side = int(math.Copysign(1, d))
			}
		}
		var had []float64
		for _, p := range past {
			if v := of(p); v != nil && *v > 0 {
				had = append(had, *v)
			}
		}
		if len(past) > 0 {
			if v := of(past[0]); v != nil && *v > 0 {
				m.Last = text(*v)
				beside(*v)
			}
		}
		if len(had) >= 3 {
			low, high, sum := slices.Min(had), slices.Max(had), 0.0
			for _, v := range had {
				sum += v
			}
			from, _ := show(low)
			to, u := show(high)
			m.Before, m.ends = from+"–"+to+u, []string{text(low), text(high)}
			if from == to {
				m.Before = to + u
			}
			w, usual := stands[lang], sum/float64(len(had))
			m.side = 0
			beside(usual)
			more, less, most, least := w.more, w.less, w.most, w.least
			if id == MeasurePace { // fewer minutes for a kilometre are faster
				more, less, most, least = w.slower, w.faster, w.slowest, w.fastest
			}
			switch d := *now - usual; {
			case math.Abs(d) <= near(usual):
				m.Stands = w.same
			case d > 0 && *now > high:
				m.Stands = most
			case d > 0:
				m.Stands = more
			case *now < low:
				m.Stands = least
			default:
				m.Stands = less
			}
		}
		out = append(out, m)
	}
	add(MeasureDuration, func(p PastSession) *float64 { return &p.Minutes }, unit(l.minute), share(0.07))
	add(MeasureEnergy, func(p PastSession) *float64 { return p.KCal }, unit(l.kcal), share(0.07))
	add(MeasurePulse, func(p PastSession) *float64 { return p.HR }, unit(l.bpm), func(float64) float64 { return 4 })
	if s.Peak != nil && !still[s.Name] && (s.HR == nil || *s.Peak >= *s.HR) {
		out = append(out, Measure{ID: MeasurePeak, This: whole(*s.Peak) + " " + l.bpm})
	}
	if covers[s.Name] {
		add(MeasureDistance, func(p PastSession) *float64 { return p.KM }, func(v float64) (string, string) { return decimal(v), " " + l.km }, share(0.07))
	}
	switch {
	case onFoot[s.Name]:
		add(MeasurePace, perKM, func(v float64) (string, string) {
			seconds := int(math.Round(v * 60))
			return fmt.Sprintf("%d:%02d", seconds/60, seconds%60), " " + l.minute + "/" + l.km
		}, share(0.03))
	case onWheels[s.Name]:
		add(MeasureSpeed, perHour, func(v float64) (string, string) { return decimal(v), " " + l.km + "/" + l.hour }, share(0.03))
	}
	return out
}
