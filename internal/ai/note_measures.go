package ai

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"health-receiver/internal/dayfacts"
)

// The note of a workout holds numbers. measureProblem keeps each of them with its
// measure and with its session: this one or an earlier one.

const (
	noteMeasures    = 4
	noteMeasuresOut = 3 // for a walk, of which there are many
)

var (
	// notePerMinute is the unit of the pulse in words, not a length.
	notePerMinute = regexp.MustCompile(`(?i)(ударов|удара|удар|otkucaja|otkucaj|beats)\s+(?:в минуту|u minuti|u minutu|per minute|a minute)`)
	noteDigits    = regexp.MustCompile(`\d+`)
	// noteRange joins the two ends of a range, which share the unit of the second.
	noteRange = regexp.MustCompile(`(?i)^\s*(?:[-–—]|до|to|do)\s*$`)
)

// noteCounted is the word a count of the story stands before.
var noteCounted = regexp.MustCompile(`^[\s-]+\p{L}`)

// noteAmong stands before the count of the earlier sessions.
var noteAmong = regexp.MustCompile(`(?i)(?:^|\s)(?:из|из последних|из прошлых|среди последних|среди прошлых|за последние|of|of the|of the last|of the previous|of your previous|of your last|of the past|od|od poslednjih|od prethodnih)\s+$`)

type measureWord struct {
	ids []string
	re  *regexp.Regexp
}

func measureWords(energy, peak, mean, pulse, distance, pace, speed, duration string) []measureWord {
	re := func(p string) *regexp.Regexp { return regexp.MustCompile(dayLeft + dayPattern(p) + dayRight) }
	return []measureWord{
		{[]string{dayfacts.MeasureEnergy}, re(energy)},
		{[]string{dayfacts.MeasurePeak}, re(peak)},
		{[]string{dayfacts.MeasurePulse}, re(mean)},
		{[]string{dayfacts.MeasurePulse, dayfacts.MeasurePeak}, re(pulse)},
		{[]string{dayfacts.MeasureDistance}, re(distance)},
		{[]string{dayfacts.MeasurePace}, re(pace)},
		{[]string{dayfacts.MeasureSpeed}, re(speed)},
		{[]string{dayfacts.MeasureDuration}, re(duration)},
		{[]string{dayfacts.MeasureEnergy, dayfacts.MeasureDuration}, re(`took`)}, // kilocalories or minutes
	}
}

var noteMeasureWords = map[string][]measureWord{
	"ru": measureWords(`ккал|калори*|энерги*|расход*|сожг*|сгор*|ушло|забрал[аои]?`,
		`пик*|максим*|выше всего|сам(?:ый|ого|ым) высок*|доход*|дош[её]л|добира*|добрал*|забрал(?:ся|ась|ось)|забирал(?:ся|ась)|подн[ия]*|подскоч*|верхн*`,
		`средн*`, `пульс*|удар*`, `километр*|дистанц*|расстояни*|прошл[оаи]сь|путь`, `темп*`, `скорост*`, `минут*|длил*|продолж*|дольше|длинн*|короче|коротк*|по времени`),
	"en": measureWords(`kcal|calori*|energy|burn*`,
		`peak*|maxim*|highest|topped|reach*|climb*|rose|up to|high of|hit`,
		`mean|average*|averaging`, `pulse|heart rate|beats?|bpm`, `kilomet*|distance|far|farther`, `pace`, `speed`, `minutes?|lasted|long|longer|longest|short*|duration`),
	"sr": measureWords(`kcal|kalorij*|energij*|potroš*|odne*|otišlo|uze*`,
		`vrhun*|vrh|maksim*|najviš*|dosti*|popeo|penja*|skoči*`,
		`proseč*|prosek*|srednj*`, `puls*|otkucaj*`, `kilomet*|razdaljin*|distanc*`, `temp*`, `brzin*`, `minut*|traja*|duž*|duži*|dug*|krać*|krat*`),
}

// noteEarlier marks a number of an earlier session, noteLast that of the last one.
var (
	noteEarlier = dayWords(
		[]string{`раньше|прежн*|прежде|прошл*|обычн*|до этого|до того|против|вместо|чем|предыдущ*|недавн*|недел[юи] назад|был[ои]? от|тогда`},
		[]string{`earlier|before|last|previous*|usual*|against|than|instead|recent*|ago|then|down from|up from|where it was|where they|those`},
		[]string{`ranij*|pre|prošl*|obično|uobičajen*|prethodn*|protiv|nego|od|umesto|nedavn*|tada`})
	noteLast = dayWords(
		[]string{`(?:в )?прошл(?:ый|ом|ого) раз*|неделю назад|на прошл* (?:игре|трениров*|занят*)`},
		[]string{`last time|a week ago|(?:the )?(?:last|previous) (?:session|game|match|run|ride|time)`},
		[]string{`prošl(?:i|og) put*|pre nedelju dana|na prošl* *`})
)

// unitMeasures says which measures a written unit can belong to.
var unitMeasures = map[string][]string{
	dayfacts.UnitKCal: {dayfacts.MeasureEnergy}, dayfacts.UnitDuration: {dayfacts.MeasureDuration},
	dayfacts.UnitBPM: {dayfacts.MeasurePulse, dayfacts.MeasurePeak}, dayfacts.UnitKM: {dayfacts.MeasureDistance},
	dayfacts.UnitClock: {dayfacts.MeasurePace}, dayfacts.UnitSpeed: {dayfacts.MeasureSpeed},
}

func measureProblem(in dayfacts.Input, text, lang string) string {
	given := map[string]bool{}
	for _, v := range in.MeasureValues() {
		for _, d := range dayfacts.Numbers(v, lang) {
			given[d.Value] = true
		}
	}
	counts := in.StoryCounts()
	used := map[string]bool{}
	text = notePerMinute.ReplaceAllString(text, "$1")
	var told []string // the measure of the sentence before
	for _, sentence := range daySentenceEnd.Split(text, -1) {
		s, numbers := dayfacts.NumbersAt(sentence, lang)
		var current []string
		end := 0
		for i, n := range numbers {
			if n.Unit == "" && slices.Contains(counts, n.Value) &&
				(!given[n.Value] && noteCounted.MatchString(s[n.End:]) || noteAmong.MatchString(s[:n.Start])) {
				end = n.End
				continue // "a break of 3 weeks", "the 8 earlier walks"
			}
			// The number must stand as given: a duration in hours is another text.
			if !given[n.Value] {
				return "a number that was not given: " + s[n.Start:n.End]
			}
			if written := s[n.Start:n.End]; n.Unit == dayfacts.UnitDuration && !strings.HasPrefix(written, n.Value) {
				return "keep the minutes as given, not in hours: " + written
			}
			before := s[end:n.Start]
			unit := n.Unit
			joined := i+1 < len(numbers) && noteRange.MatchString(s[n.End:numbers[i+1].Start])
			if unit == "" && joined {
				unit = numbers[i+1].Unit
			}
			named := lastMeasure(before, lang)
			switch own := unitMeasures[unit]; {
			case own == nil && unit != "":
				return fmt.Sprintf("a number that was not given: %s %s", n.Value, n.Unit)
			case own != nil && len(own) > 1 && len(named) == 1 && slices.Contains(own, named[0]):
				current = named
			case own != nil && len(own) > 1 && len(current) == 1 && slices.Contains(own, current[0]):
			case own != nil:
				current = own
			case named != nil:
				current = named
			case current == nil:
				until := len(s)
				if i+1 < len(numbers) {
					until = numbers[i+1].Start
				}
				current = firstMeasure(s[n.End:until], lang)
			}
			if current == nil {
				current = told
			}
			if current == nil {
				return "say what the number is: " + n.Value
			}
			id, problem := measureHolds(in, current, n.Number, before, s[:n.Start], clauseAfter(s, n.End), lang)
			if problem != "" {
				return problem
			}
			used[id] = true
			end, told = n.End, current
		}
	}
	limit := noteMeasures
	if in.Walk {
		limit = noteMeasuresOut
	}
	if len(used) > limit {
		return fmt.Sprintf("too many numbers: keep the %d most telling measures", limit)
	}
	return ""
}

// measureHolds finds the measure among ids that has the number and checks that the
// words around it name the right session.
func measureHolds(in dayfacts.Input, ids []string, n dayfacts.Number, near, before, after, lang string) (string, string) {
	has := func(values []string) bool {
		return slices.ContainsFunc(values, func(v string) bool {
			got := dayfacts.Numbers(v, lang)
			return len(got) > 0 && got[0].Value == n.Value
		})
	}
	for _, m := range in.Measures {
		if !slices.Contains(ids, m.ID) || !has(m.Values()) {
			continue
		}
		this, past := has([]string{m.This}), has(m.Past())
		earlier := noteEarlier[lang].MatchString(near)
		switch {
		case !this && !noteEarlier[lang].MatchString(before) && !noteEarlier[lang].MatchString(after):
			return "", fmt.Sprintf("%s is of an earlier session, say so before the number", n.Value)
		case this && !past && earlier && noteCloses(near, lang):
			return "", fmt.Sprintf("%s is of this workout, not of an earlier one", n.Value)
		case noteLast[lang].MatchString(near) && !this && !has([]string{m.Last}):
			return "", fmt.Sprintf("%s is not the value of the last time", n.Value)
		}
		return m.ID, ""
	}
	return "", fmt.Sprintf("%s belongs to another measure than %s", n.Value, strings.Join(ids, " or "))
}

// clauseAfter is what follows a number up to the next mark or number.
func clauseAfter(s string, at int) string {
	rest := s[at:]
	if i := strings.IndexAny(rest, ",;:—0123456789"); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

// noteCloses reports whether the words of an earlier session stand right before the
// number, in its own clause.
func noteCloses(near, lang string) bool {
	clause := near[strings.LastIndexAny(near, ",;:—")+1:]
	return noteLast[lang].MatchString(clause) || noteBefore[lang].MatchString(clause)
}

var noteBefore = dayWords([]string{`раньше|прежде|обычно|до этого`}, []string{`earlier|usually|before`}, []string{`ranije|obično|pre`})

func lastMeasure(s, lang string) []string {
	if i := strings.LastIndexAny(s, ",;:—"); i >= 0 {
		if own := lastMeasure(s[i+1:], lang); own != nil {
			return own
		}
	}
	var found []string
	at := -1
	for _, w := range noteMeasureWords[lang] {
		for _, m := range w.re.FindAllStringIndex(s, -1) {
			if m[0] > at {
				at, found = m[0], w.ids
			}
		}
	}
	// "The mean pulse reached": the mean decides, then the word of the highest one.
	if slices.Contains(found, dayfacts.MeasurePulse) || slices.Contains(found, dayfacts.MeasurePeak) {
		for _, i := range []int{2, 1} {
			if w := noteMeasureWords[lang][i]; w.re.MatchString(s) {
				return w.ids
			}
		}
	}
	return found
}

func firstMeasure(s, lang string) []string {
	var found []string
	at := len(s) + 1
	for _, w := range noteMeasureWords[lang] {
		if m := w.re.FindStringIndex(s); m != nil && m[0] < at {
			at, found = m[0], w.ids
		}
	}
	return found
}
