package ai

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"health-receiver/internal/copylint"
	"health-receiver/internal/dayfacts"
)

const (
	dayMaxTitleWords = 7
	dayMaxText       = 320
	dayMaxLine       = 140 // the action and each section
)

// daySectionMetrics says which facts a section speaks of.
var daySectionMetrics = map[string][]string{
	"sleep":    {"sleep"},
	"recovery": {"recovery", "night_hr", "night_hrv"},
	"energy":   {"energy", "load", "steps"},
}

// Go's \b is ASCII-only, so the left edge of a Russian or Serbian word is explicit.
const wordStart = `(?i)(?:^|[^\p{L}])`

// dayBanned catches medicine, invented causes and promises.
var dayBanned = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(wordStart + `(?:диагноз|болезн|болен(?:[^\p{L}]|$)|больна|болеешь|заболе|простуд|грипп|орви|врач|доктор|лекарств|таблетк|вирус|инфекц|симптом|температур|гормон|кортизол|аритми|апноэ|бессонниц|перетрен|из-за|из за|потому|оттого|благодаря|поэтому|так как|поскольку|вследствие|по причине|вызва[нл]|привел|привёл|приводит|гарант|завтра (?:\p{L}+ ){0,3}(?:будет|станет|вернётся|вернется|восстанов|прид[её]т))|(?:будет|станет) (?:легче|лучше)`),
	"en": regexp.MustCompile(`(?i)\b(?:diagnos|illness|disease|sick|flu\b|doctor|physician|medic|medication|pills?\b|virus|infect|symptom|fever|temperature|hormon|cortisol|arrhythm|apnea|insomnia|overtrain|because|due to|thanks to|owing to|caus(?:e|ed|es|ing)\b|as a result|led to|leads to|therefore|that['’]s why|guarantee|tomorrow (?:\w+ ){0,3}(?:will|you['’]ll)|you(?:['’]ll| will) (?:feel|be|sleep|recover))`),
	"sr": regexp.MustCompile(wordStart + `(?:dijagnoz|bolest|bolesn|razbol|prehlad|grip(?:[^\p{L}]|$)|lekar|lekov|lek(?:[^\p{L}]|$)|virus|infekc|simptom|temperatur|hormon|kortizol|aritmij|apnej|nesanic|zbog|zato|zahvaljujući|jer(?:[^\p{L}]|$)|pošto|budući da|usled|dovelo|izazva|garant|sutra (?:\p{L}+ ){0,3}(?:će|ćeš|biće)|bićeš|osećaćeš)`),
}

// dayGender adds past-tense verbs that the card's facts invite.
var dayGender = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(wordStart + `(?:проспал|проходил|набрал|сделал|находил|гулял)(?:а|ся|ась)?(?:[^\p{L}]|$)`),
}

// dayRunOrders finds instructions to train that name no training.
var dayRunOrders = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(wordStart + `((?:по)?бегай|пробегись|(?:сходи|выйди|отправляйся) (?:на пробежку|в зал)|иди в зал|(?:проведи|сделай|добавь|устрой|запланируй) (?:\p{L}+ )?трениров\p{L}*)`),
	"en": regexp.MustCompile(`(?i)\b(go for a run|go running|hit the gym|go to the gym)\b`),
	"sr": regexp.MustCompile(wordStart + `(trči|otrči|idi (?:na trčanje|u teretanu))`),
}

// dayMetrics finds the measures a sentence names. The variability goes first: its
// name holds the word for the pulse.
type dayMetric struct {
	id string
	re *regexp.Regexp
}

func metricWords(pairs ...[2]string) []dayMetric {
	out := make([]dayMetric, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, dayMetric{p[0], regexp.MustCompile(p[1])})
	}
	return out
}

var dayMetricWords = map[string][]dayMetric{
	"ru": metricWords(
		[2]string{"night_hrv", `(?i)вариабельност\p{L}*(?: ночного)?(?: сердечного ритма| пульса)?|hrv`},
		[2]string{"night_hr", `(?i)пульс\p{L}*`},
		[2]string{"sleep", wordStart + `(?:сон|сна|сну|сном|сне|спал\p{L}*|поспал\p{L}*|проспал\p{L}*|выспал\p{L}*)(?:[^\p{L}]|$)`},
		[2]string{"recovery", `(?i)восстанов\p{L}*`},
		[2]string{"steps", wordStart + `шаг(?:а|ов|и|ам)?(?:[^\p{L}]|$)`},
		[2]string{"load", `(?i)нагрузк\p{L}*`},
		[2]string{"energy", `(?i)энерги\p{L}*`},
	),
	"en": metricWords(
		[2]string{"night_hrv", `(?i)(?:heart rate )?variability|\bhrv\b`},
		[2]string{"night_hr", `(?i)\b(?:pulse|heart rate)\b`},
		[2]string{"sleep", `(?i)\b(?:sleep|slept|asleep)\b`},
		[2]string{"recovery", `(?i)\brecover\w*`},
		[2]string{"steps", `(?i)\bsteps?\b`},
		[2]string{"load", `(?i)\bload\b`},
		[2]string{"energy", `(?i)\benergy\b`},
	),
	"sr": metricWords(
		[2]string{"night_hrv", `(?i)varijabilnost\p{L}*(?: noćnog)?(?: srčanog ritma| pulsa)?|hrv`},
		[2]string{"night_hr", wordStart + `puls\p{L}*`},
		[2]string{"sleep", wordStart + `(?:san|sna|snu|snom|spava\p{L}*)(?:[^\p{L}]|$)`},
		[2]string{"recovery", `(?i)oporav\p{L}*`},
		[2]string{"steps", wordStart + `(?:korak\p{L}*|koraci)`},
		[2]string{"load", `(?i)opterećenj\p{L}*`},
		[2]string{"energy", `(?i)energij\p{L}*`},
	),
}

// daySleeping is "in sleep": it places a night value and names no second measure.
var daySleeping = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(`(?i)во сне|во время сна`),
	"en": regexp.MustCompile(`(?i)\b(?:while asleep|in your sleep|during sleep|in sleep)\b`),
	"sr": regexp.MustCompile(`(?i)u snu|tokom sna`),
}

var dayLower = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(wordStart + `(?:ниже|меньше|короче|(?:самый|самое|самая|самые) (?:низк|коротк|мал)|просел|упал|снизил)`),
	"en": regexp.MustCompile(`(?i)\b(?:lower|less|fewer|shorter|lowest|least|shortest|below|dropped|fell)\b`),
	"sr": regexp.MustCompile(wordStart + `(?:niže|niži|niža|manje|manji|manja|kraće|kraći|kraća|najniž|najmanj|najkrać|ispod)`),
}

var dayHigher = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(wordStart + `(?:выше|больше|дольше|длиннее|(?:самый|самое|самая|самые) (?:высок|долг|длинн|больш)|вырос|поднял)`),
	"en": regexp.MustCompile(`(?i)\b(?:higher|more|longer|highest|longest|the most|above|rose|climbed)\b`),
	"sr": regexp.MustCompile(wordStart + `(?:više|viši|viša|veće|veći|veća|duže|duži|duža|najviš|najveć|najduž|iznad)`),
}

// daySkipDirection marks a comparison that may speak of something else.
var daySkipDirection = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(wordStart + `(?:не|обычно)(?:[^\p{L}]|$)`),
	"en": regexp.MustCompile(`(?i)\b(?:no|not|usually|isn['’]t)\b`),
	"sr": regexp.MustCompile(wordStart + `(?:ne|nije|obično)(?:[^\p{L}]|$)`),
}

var daySentenceEnd = regexp.MustCompile(`[.!?…]+(?:\s+|$)`)

// cleanDayCard applies what the code decides itself: the restricted action is the
// server's, and a section that has nothing to stand on or breaks a rule goes.
func cleanDayCard(in dayfacts.Input, card DayCard, lang string) DayCard {
	card.Title, card.Text, card.Action = strings.TrimSpace(card.Title), strings.TrimSpace(card.Text), strings.TrimSpace(card.Action)
	if in.Decision.Restricted {
		card.Action = in.Decision.Action
	}
	sections := map[string]string{}
	for _, key := range daySectionKeys {
		s := strings.TrimSpace(card.Sections[key])
		notable := slices.ContainsFunc(in.Items(), func(f dayfacts.Item) bool {
			return f.Notable && slices.Contains(daySectionMetrics[key], f.ID)
		})
		if !notable || sectionProblem(in, s, lang) != "" {
			s = ""
		}
		sections[key] = s
	}
	card.Sections = sections
	return card
}

// DayProblem names the first rule the card breaks, or "" for a good one.
func DayProblem(in dayfacts.Input, card DayCard, lang string) string {
	restricted := in.Decision.Restricted
	switch {
	case card.Title == "" || card.Text == "":
		return "title and text must not be empty"
	case len(strings.Fields(card.Title)) > dayMaxTitleWords:
		return "the title is longer than seven words"
	case utf8.RuneCountInString(card.Text) > dayMaxText:
		return "the text is too long"
	case !restricted && utf8.RuneCountInString(card.Action) > dayMaxLine:
		return "the action is too long"
	case repeatsTitle(card.Title, card.Text):
		return "the text repeats the title"
	case restricted && card.Action != in.Decision.Action:
		return "keep the restricted action verbatim"
	}
	known := []string{}
	for _, f := range in.Items() {
		known = append(known, f.ID)
	}
	if in.Shift != nil {
		known = append(known, in.Shift.ID)
	}
	for _, id := range card.Facts {
		if !slices.Contains(known, id) {
			return "unknown fact id: " + id
		}
	}
	// The server's own restricted advice is not the writer's to fix.
	written := []string{card.Title, card.Text}
	if !restricted && card.Action != "" {
		written = append(written, card.Action)
	}
	for _, s := range written {
		if p := lineProblem(in, s, lang); p != "" {
			return p
		}
	}
	if p := mainProblem(in, card, written, lang); p != "" {
		return p
	}
	if advice := conclusionAdvice[lang][in.Kind]; !restricted && advice != nil && in.Kind != "quiet" && !advice.MatchString(card.Action) {
		return "the action is missing or changed: " + in.Decision.Action
	}
	for _, key := range daySectionKeys {
		if s := card.Sections[key]; s != "" {
			if p := sectionProblem(in, s, lang); p != "" {
				return "section " + key + ": " + p
			}
		}
	}
	return ""
}

// repeatsTitle finds the title as whole words in the text.
func repeatsTitle(title, text string) bool {
	return regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])` + regexp.QuoteMeta(strings.TrimRight(title, ".")) + `(?:[^\p{L}\p{N}]|$)`).MatchString(text)
}

func sectionProblem(in dayfacts.Input, s, lang string) string {
	if s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) > dayMaxLine {
		return "too long"
	}
	return lineProblem(in, s, lang)
}

// lineProblem holds the rules every written line follows on its own.
func lineProblem(in dayfacts.Input, s, lang string) string {
	cyrillic := strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Cyrillic, r) })
	switch {
	case strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.So, r) || r == '!' || r == '\n' }):
		return "no emoji, exclamation marks or line breaks"
	case (lang == "ru") != cyrillic:
		return "wrong language"
	}
	if word := dayBanned[lang].FindString(s); word != "" {
		return "forbidden word (illness, cause or promise): " + strings.TrimSpace(word)
	}
	if found := dayGenderWord(s, lang); found != "" {
		return "shows the reader's gender: " + found
	}
	given := in.Numbers(lang)
	for _, n := range dayfacts.Numbers(s, lang) {
		if !given.Has(n) {
			return fmt.Sprintf("a number that was not given: %s %s", n.Value, n.Unit)
		}
	}
	said := strings.Join(in.Strings(), " ")
	for _, found := range conclusionCounts[lang].FindAllStringSubmatch(s, -1) {
		if !countStem(strings.Fields(found[1])[0], lang).MatchString(said) {
			return "a count that was not given: " + found[1]
		}
	}
	for _, sentence := range daySentenceEnd.Split(s, -1) {
		if p := sentenceProblem(in, sentence, lang); p != "" {
			return p
		}
	}
	if p := trainingProblem(in, s, lang); p != "" {
		return p
	}
	if problems := copylint.Check(lang, s); len(problems) > 0 {
		return problems[0]
	}
	return ""
}

func dayGenderWord(s, lang string) string {
	if re := conclusionGender[lang]; re != nil {
		for _, found := range re.FindAllStringSubmatch(conclusionBody.ReplaceAllString(s, ""), -1) {
			if len(found) > 1 && slices.Contains(conclusionNotVerbs, strings.ToLower(found[1])) {
				continue
			}
			return strings.TrimSpace(found[0])
		}
	}
	if re := dayGender[lang]; re != nil {
		return strings.TrimSpace(re.FindString(s))
	}
	return ""
}

// dayNamed lists the measures a sentence names.
func dayNamed(sentence, lang string) []string {
	rest := daySleeping[lang].ReplaceAllString(sentence, " ")
	var named []string
	for _, m := range dayMetricWords[lang] {
		if m.re.MatchString(rest) {
			named = append(named, m.id)
			rest = m.re.ReplaceAllString(rest, " ")
		}
	}
	return named
}

// sentenceProblem checks a sentence that names exactly one measure: its numbers
// are that measure's or a workout's, and a comparison next to the value agrees
// with the usual one.
func sentenceProblem(in dayfacts.Input, sentence, lang string) string {
	named := dayNamed(sentence, lang)
	numbers := dayfacts.Numbers(sentence, lang)
	if len(named) != 1 || len(numbers) == 0 {
		return ""
	}
	own := []string{in.Time}
	var value, usual string
	for _, f := range in.Items() {
		if f.ID == named[0] {
			own = append(own, f.Value, f.Usual, f.Place, f.Week, f.WeekBefore)
			value, usual = f.Value, f.Usual
		}
	}
	if s := in.Shift; s != nil && s.ID == named[0] {
		own = append(own, s.Week, s.WeekBefore)
	}
	for _, w := range in.Workouts {
		own = append(own, w.Duration, w.HeartRate, w.Distance, w.UsualMinutes, w.UsualHR)
	}
	for _, a := range in.Answers {
		own = append(own, a.When)
	}
	allowed := dayfacts.NumberSet{{Value: "7", Unit: dayfacts.UnitDays}: true, {Value: "100"}: true}
	for _, s := range own {
		for _, n := range dayfacts.Numbers(s, lang) {
			allowed[n] = true
		}
	}
	for _, n := range numbers {
		if !allowed.Has(n) {
			return fmt.Sprintf("%s %s belongs to another measure than %s", n.Value, n.Unit, named[0])
		}
	}
	if value == "" || !hasNumber(numbers, value, lang) || daySkipDirection[lang].MatchString(sentence) {
		return ""
	}
	lower, higher := dayLower[lang].MatchString(sentence), dayHigher[lang].MatchString(sentence)
	v, u := firstAmount(value, lang), firstAmount(usual, lang)
	if lower && !higher && v > u || higher && !lower && v < u {
		return fmt.Sprintf("wrong direction: %s is %s against a usual %s", named[0], value, usual)
	}
	return ""
}

func firstAmount(s, lang string) float64 {
	n := dayfacts.Numbers(s, lang)
	if len(n) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(n[0].Value, 64)
	return v
}

// hasNumber reports whether the amount of a display string is among the numbers.
func hasNumber(numbers []dayfacts.Number, display, lang string) bool {
	want := dayfacts.Numbers(display, lang)
	return len(want) > 0 && slices.ContainsFunc(numbers, func(n dayfacts.Number) bool {
		return dayfacts.NumberSet{want[0]: true}.Has(n)
	})
}

// mainProblem requires the card to be about what the server chose.
func mainProblem(in dayfacts.Input, card DayCard, written []string, lang string) string {
	head := dayfacts.Numbers(card.Title+". "+card.Text, lang)
	if in.Main != nil {
		if !hasNumber(head, in.Main.Value, lang) {
			return "the main fact is missing: give " + in.Main.Value + " in the title or text"
		}
		return ""
	}
	all := dayfacts.Numbers(strings.Join(written, ". "), lang)
	if !slices.ContainsFunc(all, func(n dayfacts.Number) bool { return n.Unit != dayfacts.UnitClock }) {
		return ""
	}
	if s := in.Shift; s != nil && (hasNumber(all, s.Week, lang) || hasNumber(all, s.WeekBefore, lang)) {
		return ""
	}
	return "an ordinary day takes the numbers of the weekly shift or none"
}

// trainingProblem keeps the decision: no call to train unless it is allowed, then
// only with a condition; with a restriction no talk of moving at all.
func trainingProblem(in dayfacts.Input, s, lang string) string {
	if in.Decision.Restricted {
		if found := conclusionClause(conclusionMoves, s, lang); found != "" {
			return "suggests moving beside the restricted action: " + found
		}
	}
	for _, sentence := range daySentenceEnd.Split(s, -1) {
		found := conclusionOrder(sentence, lang)
		if found == "" {
			found = conclusionClause(dayRunOrders, sentence, lang)
		}
		if found == "" {
			found = strings.TrimSpace(conclusionInvites[lang].FindString(sentence))
		}
		if found == "" {
			continue
		}
		if !in.Decision.TrainingAllowed {
			return "calls to train against the decision: " + found
		}
		if !conclusionAdvice[lang]["room"].MatchString(sentence) {
			return "training is offered only with a condition: " + found
		}
	}
	return ""
}
