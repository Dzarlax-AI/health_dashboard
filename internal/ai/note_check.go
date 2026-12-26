package ai

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"health-receiver/internal/dayfacts"
)

// Texts without numbers still claim things: a long night, a calm pulse, little
// energy. claimProblem holds such words against the facts, and noteOnly finds what
// a note may never say.

// claimRule reads one measure in one language. A clause that names the measure and
// says high or low must agree with the fact; skip marks a clause about something
// else, such as another night or energy that was spent.
type claimRule struct {
	metric                      string
	noun, high, low, skip, drop *regexp.Regexp
}

func claim(metric, noun, high, low, skip, drop string) claimRule {
	re := func(p string) *regexp.Regexp { return regexp.MustCompile(dayLeft + dayPattern(p) + dayRight) }
	return claimRule{metric, re(noun), re(high), re(low), re(skip), re(drop)}
}

var claims = map[string][]claimRule{
	"ru": {
		claim("sleep", `ночь|ночи|сон|сна|поспать|поспалось|спалось`,
			`длинн*|подлинн*|долг|долгий|долгая|долгой|долгим|долгую|долго|дольше|подольше|больше`,
			`коротк*|короче|покороче|коротковат*|меньше|поменьше|мало`,
			`прошл*|предыдущ*|вчера*|накануне|прежн*|понедельник*|вторник*|сред[уы]|четверг*|пятниц*|суббот*|воскресень*|дотянул*|с тех пор|так и не|ни разу`,
			`за долгое время|долгое время|(?:больше|меньше) (?:месяца|недели|года|недель)`),
		claim("night_hr", `пульс*`,
			`выше|высок*|поднял*|поднимал*|подскоч*|учащ*|неспокойн*`,
			`спокойн*|ниже|низк*|тих*|тише|опустил*|опускал*|снизил*|медленн*|реже`,
			`вариабельн*|ходьб*|прогулк*|теннис*|трениров*|корт*|пробежк*|бег*|велосипед*`, `(?:выше|ниже) не`),
		claim("energy", `сил|силы|бодрости|энерги*`,
			`много|больше|побольше|хватает|полно|достаточно|навалом|прилично`,
			`мало|маловато|меньше|поменьше|немного|почти не|почти нет|чуть`,
			`ушл*|уход*|забрал*|забира*|отня*|потра*|трат*|взял*|стоил*|унес*`, `(?:больше|меньше) (?:месяца|недели|года|недель)`),
	},
	"en": {
		claim("sleep", `night|nights|sleep|slept`,
			`long|longer|longest|more`, `short|shorter|shortest|less|little`,
			`before|previous|monday*|tuesday*|wednesday*|thursday*|friday*|saturday*|sunday*|since then|earlier|yesterday*|no long`,
			`long (?:while|time|walk*|way|day|break|ago)|no longer|as long as|(?:more|less) than a (?:week|month|year)|(?:a )?little (?:longer|shorter|more|less)`),
		claim("night_hr", `pulse|heart rate`,
			`high|higher|highest|raised|rose|climbed|faster`, `calm|calmer|calmest|low|lower|lowest|slower|quiet|quieter|dropped|settled`,
			`variability|walk*|tennis|workout*|court|run|running|ride|ran`, ``),
		claim("energy", `energy`,
			`plenty|lots|a lot|much|more`, `little|less|low|hardly any|not much|drained`,
			`took|take|takes|spent|used|cost|costs|went|gave|gives`, `(?:more|less) than a (?:week|month|year)|(?:a )?little (?:more|less)`),
	},
	"sr": {
		claim("sleep", `noć|noći|san|sna|spavanj*|spavalo|spavati`,
			`dug|duga|duge|dugu|dugi|dugom|duže|duža|duži|najduž*|više`, `krat*|krać*|najkrać*|manje|malo`,
			`prethodn*|prošl*|juče*|pre nje|onoj|onog|onu|ponedelj*|utor*|sred[ue]|četvrt*|pet(?:ak|ka|kom)|subot*|nedelj*|od tada`, ``),
		claim("night_hr", `puls*`,
			`viši|više|visok*|skoči*|poras*|ubrzan*|nemiran*`, `mirn*|miran|niži|niže|nizak|nisk*|spusti*|smiri*`,
			`varijabiln*|šet*|hod*|tenis*|trening*|trč*|bicikl*|teren*`, ``),
		claim("energy", `energij*|snage`,
			`dosta|puno|mnogo|više|napretek`, `malo|manje|jedva|nema`,
			`otiš*|potroš*|uze*|odne*|odni*|troš*`, ``),
	},
}

// claimUsual says that the comparison is with the usual value, so its bare sign
// decides; without it only a value clearly apart from the usual contradicts.
var claimUsual = dayWords([]string{`обычн*|привычн*|всегда`}, []string{`usual|usually|normal|normally|always`}, []string{`obično|uobičajen*|inače|uvek`})

// claimDenied marks a clause that denies or ends what it names ("no short night
// this time", "the short nights are over"): it claims nothing that can be read here.
var claimDenied = dayWords(
	[]string{`не|нет|ни|без|мало что|никак*|закончил*|кончил*|позади|прервал*`},
	[]string{`not|no|never|_n['’]t|without|hardly|over|ended|behind`},
	[]string{`ne|nije|nisu|nema|bez|gotov*|prošl*|završ*|iza`})

// claimDaytime marks a pulse of the day, which the night value says nothing of,
// unless the clause names the night as well.
var (
	claimDaytime = dayWords(
		[]string{`дн[её]м|в (?:середине|первой половине|второй половине) дня|в течение дня|поко[ейя]|стресс*`},
		[]string{`(?:during|middle of|in) the day|daytime|midday|afternoon|at rest|resting|stress*`},
		[]string{`danju|(?:sredinom|tokom|u toku) dana|podne|miru|mirovanj*|stres*`})
	claimAtNight = dayWords(
		[]string{`ноч*|во сне`},
		[]string{`night*|overnight|sleep*|slept|asleep`},
		[]string{`noć*|snu`})
)

func claimProblem(in dayfacts.Input, s, lang string) string {
	items := in.Items()
	for _, sentence := range daySentenceEnd.Split(s, -1) {
		for _, clause := range dayClauses(sentence, lang) {
			usual := claimUsual[lang].MatchString(clause)
			if claimDenied[lang].MatchString(clause) {
				continue
			}
			bare := daySleeping[lang].ReplaceAllString(clause, " ")
			turned := dayUsually[lang].MatchString(dayThanUsual[lang].ReplaceAllString(bare, " "))
			daytime := claimDaytime[lang].MatchString(clause) && !claimAtNight[lang].MatchString(clause)
			for _, r := range claims[lang] {
				i := slices.IndexFunc(items, func(f dayfacts.Item) bool { return f.ID == r.metric })
				if i < 0 || turned || !r.noun.MatchString(bare) || r.skip.MatchString(bare) || daytime && r.metric == "night_hr" {
					continue
				}
				rest := r.drop.ReplaceAllString(bare, " ")
				high, low := r.high.MatchString(rest), r.low.MatchString(rest)
				if high == low {
					continue
				}
				f := items[i]
				side := f.Side
				if usual && f.Off != 0 {
					side = f.Off
				}
				if high && side < 0 || low && side > 0 {
					return fmt.Sprintf("says the opposite: %s is %s against a usual %s", f.ID, f.Value, f.Usual)
				}
			}
		}
	}
	return ""
}

// noteAdvice finds calls to do something. A note stands without the decision of
// the day, so it may tell of the day but never what to do with it.
var noteAdvice = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(dayLeft + dayPattern(`отдохни*|отдыхай*|поспи*|спи|выпей*|пей|попей|ляг*|прогуляй*|погуляй*|пройдись|попробуй*|старайся|сделай*|займись|двигайся|побереги*|береги*|не забудь*|дай себе|устрой*|возьми|пользуйся|наслаждайся|самое время|время для|хороший день для|хватит (?:на|для)|подвиг*|тебе (?:стоит|нужно|надо|пора|можно)`) + dayRight),
	"en": regexp.MustCompile(`(?i)(?:^|[.!?,;:–—]\s*|\b(?:so|and|then|just) )(?:have a|take (?:it|a|some)|get some|rest|drink|try|make sure|enjoy|let yourself|go for|use it|sleep in|relax)\b|\b(?:take it easy|time to|good (?:time|day) (?:for|to)|perfect (?:time|day) (?:for|to)|enough (?:for|to)|you (?:need|deserve|might want))\b`),
	"sr": regexp.MustCompile(dayLeft + dayPattern(`odmori|odmorite|odmaraj*|popij*|pij|spavaj|prošetaj*|uživaj*|iskoristi|iskoristite|čuvaj*|uzmi|napravi|pravo vreme|vreme je za|dobar dan za|dovoljno za`) + dayRight),
}

// notePeriods finds spans and shares that a note counts by itself: the server's
// own words must hold them.
var notePeriods = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(dayLeft + `(` + dayPattern(`(?:полтора|полторы|два|две|три|четыре|пять|шесть|семь|восемь|девять|десять|одиннадцать|двенадцать) (?:_ )?(?:час*|минут*|дн*|день|ноч*|недел*|месяц*|километр*|удар*)|месяц*|полгода|полугод*|год|года|году|вдвое|втрое|в разы|наполовину|вполовину`) + `)` + dayRight),
	"en": regexp.MustCompile(`(?i)\b((?:two|three|four|five|six|seven|eight|nine|ten|eleven|twelve) (?:\w+ )?(?:hours?|minutes?|days?|nights?|weeks?|months?|kilomet\w+|beats?)|months?|years?|half|twice as|double)\b`),
	"sr": regexp.MustCompile(dayLeft + `(` + dayPattern(`(?:dva|dve|tri|četiri|pet|šest|sedam|osam|devet|deset|jedanaest|dvanaest) (?:_ )?(?:sat*|minut*|dan*|noć*|nedelj*|mesec*|kilomet*)|mesec*|pola godine|godin*|duplo|dvostruko|upola`) + `)` + dayRight),
}

// noteNumerals are the words a digit of the server may turn into.
var noteNumerals = map[string]string{
	"два": "2", "две": "2", "три": "3", "четыре": "4", "пять": "5", "шесть": "6", "семь": "7", "восемь": "8", "девять": "9", "десять": "10", "одиннадцать": "11", "двенадцать": "12",
	"two": "2", "three": "3", "four": "4", "five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9", "ten": "10", "eleven": "11", "twelve": "12",
	"dva": "2", "dve": "2", "tri": "3", "četiri": "4", "pet": "5", "šest": "6", "sedam": "7", "osam": "8", "devet": "9", "deset": "10", "jedanaest": "11", "dvanaest": "12",
}

// noteOrdinals count too: the second night in a row makes two of them.
var noteOrdinals = map[string]*regexp.Regexp{
	"2": regexp.MustCompile(`(?i)втор(?:ой|ая|ое|ую)|\bsecond\b|drug[aiou]`),
	"3": regexp.MustCompile(`(?i)трет(?:ий|ья|ье|ью)|\bthird\b|treć[aeiu]`),
	"4": regexp.MustCompile(`(?i)четв[её]рт|\bfourth\b|četvrt[aiou]`),
	"5": regexp.MustCompile(`(?i)пят(?:ый|ая|ое|ую)|\bfifth\b|pet[aiou]`),
	"6": regexp.MustCompile(`(?i)шест(?:ой|ая|ое|ую)|\bsixth\b|šest[aiou]`),
	"7": regexp.MustCompile(`(?i)седьм|\bseventh\b|sedm[aiou]`),
}

// A count of nights or weeks says nothing of hours or distances (noteAmount).
// A story that says since which date gives its span in months as well.
var (
	noteSince  = regexp.MustCompile(`(?i)(?:^|[^\p{L}])(?:с|со|since|od) \d{1,2}\.? \p{L}+`)
	noteAmount = regexp.MustCompile(`(?i)(?:час|минут|километр|удар|hour|minute|kilomet|beat|sat|minut)\p{L}*$`)
	noteNights = regexp.MustCompile(`(?i)(?:ноч|night|noć)\p{L}*$`)
	noteMonths = regexp.MustCompile(`(?i)^(?:месяц|month|mesec)`)
)

func noteOnlyProblem(in dayfacts.Input, s, lang string) string {
	if found := noteAdvice[lang].FindString(s); found != "" {
		return "no advice in a note: " + strings.TrimSpace(found)
	}
	// The spine and the places count nights and weeks; the values of the facts do
	// not belong in a note in any form.
	given := strings.Join(in.Story, " ") + " " + in.Takeaway
	for _, f := range in.Items() {
		given += " " + f.Place
		if f.Week != "" {
			given += " 7"
		}
	}
	words := strings.FieldsFunc(strings.ToLower(given), func(r rune) bool { return strings.ContainsRune(" .,:;()–—", r) })
	for _, m := range notePeriods[lang].FindAllStringSubmatch(s, -1) {
		found := strings.ToLower(m[len(m)-1])
		if lang != "en" {
			found = strings.ToLower(m[2])
		}
		parts := strings.Fields(found)
		if n := noteNumerals[parts[0]]; n != "" && !noteAmount.MatchString(found) && (slices.Contains(words, n) || noteOrdinals[n] != nil && noteOrdinals[n].MatchString(given)) ||
			slices.Contains(words, parts[0]) || noteMonths.MatchString(found) && noteSince.MatchString(given) {
			continue
		}
		if n, _ := strconv.Atoi(noteNumerals[parts[0]]); in.Free && n > 0 && n <= len(in.Nights) && noteNights.MatchString(found) {
			continue // the lengths of these nights are given
		}
		return "a period or a share that was not given: " + found
	}
	return ""
}
