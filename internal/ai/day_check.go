package ai

import (
	"cmp"
	"fmt"
	"iter"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"health-receiver/internal/copylint"
	"health-receiver/internal/dayfacts"
	"health-receiver/internal/health"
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
	"ru": regexp.MustCompile(wordStart + `(?:диагноз|болезн|болен(?:[^\p{L}]|$)|больна|болеешь|заболе|простуд|грипп|орви|врач|доктор|лекарств|таблетк|вирус|инфекц|симптом|температур|гормон|кортизол|аритми|апноэ|бессонниц|перетрен|из-за|из за(?:[^\p{L}]|$)|потому|оттого|благодаря|поэтому|так как|поскольку|вследствие|по причине|вызва[нл]|привел|привёл|приводит|гарант|завтра (?:\p{L}+ ){0,3}(?:будет|станет|вернётся|вернется|восстанов|прид[её]т))|(?:будет|станет) (?:легче|лучше)`),
	"en": regexp.MustCompile(`(?i)\b(?:diagnos|illness|disease|sick|flu\b|doctor|physician|medic|medication|pills?\b|virus|infect|symptom|fever|temperature|hormon|cortisol|arrhythm|apnea|insomnia|overtrain|because|due to|thanks to|owing to|caus(?:e|ed|es|ing)\b|as a result|led to|leads to|therefore|that['’]s why|guarantee|tomorrow (?:\w+ ){0,3}(?:will|you['’]ll)|you(?:['’]ll| will) (?:feel|be|sleep|recover))`),
	"sr": regexp.MustCompile(wordStart + `(?:dijagnoz|bolest|bolesn|razbol|prehlad|grip(?:[^\p{L}]|$)|lekar|lekov|lek(?:[^\p{L}]|$)|virus|infekc|simptom|temperatur|hormon|kortizol|aritmij|apnej|nesanic|zbog|zato|zahvaljujući|jer(?:[^\p{L}]|$)|pošto|budući da|usled|dovelo|izazva|garant|sutra (?:\p{L}+ ){0,3}(?:će|ćeš|biće)|bićeš|osećaćeš)`),
}

// dayLetter is a letter of the three languages: far cheaper to compile than \p{L}.
const (
	dayLetter = `[a-zа-яёčćđšž]`
	dayLeft   = `(?i)(^|[^a-zа-яёčćđšž])`
	dayRight  = `(?:[^a-zа-яёčćđšž]|$)`
)

// dayPattern compiles whole words in a short notation: * is any ending of a word
// and _ is any one word.
func dayPattern(p string) string {
	return `(?:` + strings.NewReplacer(`*`, dayLetter+`*`, `_`, dayLetter+`+`).Replace(p) + `)`
}

// dayWords is one such list per language.
func dayWords(ru, en, sr []string) map[string]*regexp.Regexp {
	out := map[string]*regexp.Regexp{}
	for lang, list := range map[string][]string{"ru": ru, "en": en, "sr": sr} {
		out[lang] = regexp.MustCompile(dayLeft + dayPattern(strings.Join(list, "|")) + dayRight)
	}
	return out
}

// dayMedical catches conditions, care and danger.
var dayMedical = dayWords(
	[]string{`инфаркт*|инсульт*|приступ|приступа|приступы|приступом|обморок*|патолог*|осложнен*`,
		`больниц*|госпитал*|скор(?:ая|ую|ой) помощ*|скорую|неотложк*|медиц*|медик*|клиник*|кардиолог*|терапевт*`,
		`воспал*|давлени*|гиперто*|гипото*|перебо[ийяе]*|экстрасист*|тахикард*|брадикард*|фибрилл*|бол(?:ь|и|ей|ью|ит|ят)`,
		`опасн*|опасени*|угроз*|угрожа*|риск|риска|риску|риском|риске|риски|рисков|рискован*|рискуешь`,
		`сердце (?:_ ){0,3}остан*|смертельн*|ненормальн*|тревожн*|анеми*|диабет*|депресси*|выгоран*|обследу*|экг|кардиограмм*|снотворн*|мелатонин*|магни[йяею]|витамин*|таблет*`},
	[]string{`(?:heart|panic) attack*|stroke|strokes|cardiac|cardiolog*|faint|fainted|fainting`,
		`hospital*|emergenc*|ambulance*|paramedic*|clinic*|urgent care|medical*`,
		`inflam*|pressure|hypertens*|hypotens*|irregular (?:heart*|pulse|rhythm|beat*)|palpitat*|skip* (?:a )?beat*|fibrillat*|tachycard*|bradycard*|pain|pains|painful`,
		`danger*|hazard*|unsafe|threat*|risk|risks|risky`,
		`deadly|fatal|abnormal*|alarming|anemi*|diabet*|depressi*|burnout|ecg|ekg|sleeping pill*|melatonin|magnesium|vitamin*|pill|pills`},
	[]string{`infarkt*|srčan* (?:udar*|napad*)|napad|napada|napadi|moždan*|šlog*|nesvest*`,
		`bolnic*|hitn* (?:pomoć*|služb*)|hitnu|klinik*|medicin*|doktor*|kardiolog*`,
		`upala|upale|upalu|upalom|upaln*|zapaljenj*|pritisak|pritisk*|aritmi*|srce (?:_ ){0,2}preskač*|preskač* otkucaj*|tahikard*|bradikard*|fibrilac*|bol|bola|bolovi|bolova`,
		`opasn*|opasan|ugrož*|pretnj*|rizik*|rizici|rizič*`,
		`smrtonosn*|nenormaln*|alarmantn*|anemi*|dijabet*|depresi*|ekg|melatonin*|magnezijum*|vitamin*|tablet*`},
)

// dayNotMedical is everyday use of those words, dayNotCount an ordinal that
// counts nothing.
var (
	dayNotMedical = dayWords([]string{`(?:без|под) (?:_ )?давлени*`}, []string{`(?:no|without|low|under)[ -](?:_ )?pressure`}, []string{`(?:bez|pod) (?:_ )?pritis*`})
	dayNotCount   = dayWords([]string{`втор* (?:половин*|част*|дыхани*|план*)`}, []string{`second (?:half|part|wind)|(?:take|for|just) a second`}, []string{`(?:drug|treć)* (?:polovin*|deo|del*)`})
)

// dayGender adds past-tense verbs that the card's facts invite.
var dayGender = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(wordStart + `(?:(?:проспал|проходил|сделал|находил|гулял)(?:а|ся|ась)?|набрала?)(?:[^\p{L}]|$)`),
}

// dayRunOrders finds instructions to train that name no training.
var dayRunOrders = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(wordStart + `((?:по)?бегай|пробегись|(?:сходи|выйди|отправляйся) (?:на пробежку|в зал)|иди в зал|(?:проведи|сделай|добавь|устрой|запланируй) (?:\p{L}+ )?трениров\p{L}*)`),
	"en": regexp.MustCompile(`(?i)\b(go for a run|go running|hit the gym|go to the gym)\b`),
	"sr": regexp.MustCompile(wordStart + `(trči|otrči|idi (?:na trčanje|u teretanu))`),
}

// daySports are the sports a card may only put off or call finished, unless
// training is allowed. The first entry is training in general.
var daySports = daySportWords(map[string][]string{
	"ru": {`трениров*|тренинг*|спорт*|матч*|упражнен*|зарядк*|фитнес*|кардио|мяч*|приседа*|присяд*|отжима*|подтягива*|планк*|кроссфит*|выложись|на полную|хорош* нагрузк*|в (?:спорт)?зал`,
		`теннис*`, `падел*`, `сквош*`, `бадминтон*`, `футбол*`, `баскетбол*`, `волейбол*`, `хокке*`, `бейсбол*`, `гольф*`,
		`бег|бега|бегу|бегом|беге|пробеж*|забег*|марафон*`, `плавани*|заплыв*|бассейн*`, `велосипед*|велик|велика|велике|велотрен*|велопрогул*|велозаезд*|велоспорт*|велогонк*`, `бокс*|кикбокс*`, `единоборств*|карате|дзюдо`,
		`скалолаз*`, `коньк*|каток|катк*`, `лыж*|сноуборд*`, `с[её]рф*`, `греб*`, `танц*`, `степпер*`, `эллип*`},
	"en": {`workout*|training|exercis(?:e|es|ing)|sport|sports|gym|fitness|cardio|playing|ball|squats|push-ups|pull-ups|crossfit|all out`,
		`tennis`, `padel`, `squash`, `badminton`, `football|soccer`, `basketball`, `volleyball`, `hockey`, `baseball`, `golf`,
		`run|runs|running|jog*|marathon*`, `swim*`, `cycling|bike*|biking|bicycl*|ride|rides`, `boxing|kickbox*`, `martial*|karate|judo`,
		`(?:rock )?climbing`, `skating`, `ski|skiing|snowboard*`, `surf*`, `rowing`, `danc*`, `stepper`, `elliptical`},
	"sr": {`trening*|sport*|vežb*|teretan*|utakmic*|fitnes*|kardio|lopt*|čučnj*|sklek*|zgib*|krosfit*`,
		`tenis*`, `padel*`, `skvoš*`, `badminton*`, `fudbal*`, `košark*`, `odbojk*`, `hokej*`, `bejzbol*`, `golf*`,
		`trčanj*|maraton*`, `plivanj*|bazen*`, `bicikl*`, `boks*|kik`, `borilačk*|karate|džudo`,
		`penjanj*`, `klizanj*`, `skij*`, `surf*`, `veslanj*`, `ples|plesa|plesu|plesom`, `steper*`, `eliptič*`},
})

// dayGentle is any other movement; a restriction rules it out as well.
var dayGentle = daySportWords(map[string][]string{
	"ru": {`прыг*|попрыг*|подними*|поднимай*|перекоп*|вскоп*|таска*`, `прогул*|погуля*|гуля*|пройди*|пройти*|ходьб*|ходи*|походи*|пешк*|шагай*|(?:добавь|сделай) (?:_ )?шаг*|подвига*|двигай*`, `поход|похода|походом`, `йог*`, `растяж*|растян*|разомн*|размин*`, `пилатес*`},
	"en": {`walk*|stroll*|move more|moving more|(?:get|keep) moving|(?:add|take) (?:_ )?(?:_ )?steps`, `hik*`, `yoga`, `stretch*`, `pilates`},
	"sr": {`šetnj*|šeta*|prošeta*|hoda*|pešk*|pešač*|kreći se|pokreni se`, `planinar*`, `jog(?:a|e|u|om)`, `istez*|razgib*`, `pilates*`},
})

// dayPlays are verbs that call to a sport whatever its name.
var dayPlays = daySportWords(map[string][]string{
	"ru": {`(?:игра|поигра|сыгра)(?:й|ть|ем)|(?:по|про)?бега(?:й|ть)|(?:по|про)?беги|пробежать*|(?:по|про)?плава(?:й|ть)|(?:по|про)?ката(?:йся|ться)|(?:по)?тренируйся|(?:по)?тренироваться|позанима(?:йся|ться)|потанц*`},
	"en": {`play|train|work out`},
	"sr": {`(?:za|od|po)?igra(?:j|ti|š|mo)|(?:is|po|o|od)?trč(?:i|ati|iš)|(?:is|ot|za)?pliva(?:j|ti|š)|(?:is)?trenira(?:j|ti|š)|vozi(?:š|ti)?`},
})

func daySportWords(lists map[string][]string) map[string][]*regexp.Regexp {
	out := map[string][]*regexp.Regexp{}
	for lang, list := range lists {
		for _, p := range list {
			out[lang] = append(out[lang], regexp.MustCompile(dayLeft+`(`+dayPattern(p)+`)`+dayRight))
		}
	}
	return out
}

// In the lists below @ stands for the sport.
var (
	// dayPutsOff forbids the sport or moves it to another day.
	dayPutsOff = dayWords(
		[]string{`(?:без|вместо|важнее|нужнее|избегай|замени) (?:_ ){0,2}@|@ (?:_ )?завтра|(?:не|ни|нет|незачем|хватит|достаточно) (?:_ ){0,4}@`,
			`отлож*|перенес*|остав*|подожд*|пропусти|отмени|воздерж*|лишн*|хватит|достаточно|на друг* день`,
			`не (?:нуж*|надо|стоит|добавля*|начина*|планируй|сейчас|сегодня|подойд*|обязат*)`},
		[]string{`(?:no|not|_['’]t|never|without|avoid|skip|instead of|rather than|more than|enough|cancel) (?:_ ){0,4}@`,
			`postpone|put (?:(?:_|@) )?off|(?:for|to|until) (?:another|a different) day|wait|leave|skip|avoid|hold off|not (?:needed|today|tonight|now)|_n['’]t needed|is (?:over|enough)`},
		[]string{`(?:bez|umesto|nego|od|izbegavaj) (?:_ ){0,2}@|(?:ne|nemoj|nema|ni|dosta|preskoči) (?:_ ){0,4}@`,
			`odlož*|ostav*|preba[cč]*|sačeka*|pričeka*|(?:za|na) drug* dan|preskoči|otkaži|dosta|dovoljno`,
			`ne (?:treba|dodaj|počinj*|planiraj)|nije (?:potreb*|vreme|za danas)`},
	)
	// dayPlayOff is the same for a verb: the negation stands right before it.
	dayPlayOff = dayWords([]string{`(?:не|незачем|хватит) (?:_ ){0,3}@`}, []string{`(?:no|not|_['’]t|never|without) (?:_ ){0,3}@`}, []string{`(?:ne|nemoj|nema) (?:_ ){0,3}@`})
	// dayKeeps is a negation or a delay that still calls to the sport.
	dayKeeps = dayWords(
		[]string{`не (?:(?:стоит|надо|нужно) )?(?:откладыв*|пропуска*|пропусти|отменя*|переноси|забудь|забывай|помеша*|повред*|лишн*|против|бойся|отказ*|только|худш*)|почему бы`,
			`(?:врем*|сил*|мест*|энерги*) (?:для|на) (?:_ )?@`},
		[]string{`(?:not|_['’]t|never) (?:skip|miss|postpone|cancel|avoid|put off|forget|leave|hurt|only|wait)|why not|not (?:a )?bad|_n['’]t (?:a )?bad`,
			`(?:time|room|energy|strength) for (?:_ )?@`},
		[]string{`(?:ne|nemoj(?: da)?) (?:odlaž*|preskač*|zaborav*|škodi*|smeta*|samo)|nije (?:loš*|na odmet)|zašto ne|bi škodil*`,
			`(?:vreme*|snag*|mest*|energij*) (?:za|na) (?:_ )?@`},
	)
	// dayPlanned lets the sentence, not the clause, put the sport off.
	dayPlanned = dayWords([]string{`план*|заплан*|намеч*|собира*`}, []string{`plan*`}, []string{`plan*`})
	// dayAfter ties the day to a sport that is over.
	dayAfter = dayWords(
		[]string{`(?:после|во время|(?:день|дня) со?) (?:_ ){0,2}@|@ (?:день|дня)`},
		[]string{`(?:after|following|during|day (?:with|of)) (?:_ ){0,3}@|@ day`},
		[]string{`(?:posle|nakon|tokom|dan* sa?) (?:_ ){0,2}@|@ dan*`},
	)
	// dayDone says a sport is over, unless dayAgain asks for more of it.
	dayDone = dayWords(
		[]string{`уже|был|была|было|были|прош[её]л|прошл[аои]|позади|сыгран*|сделан*|за плечами|законч*|заверш*|длил*|занял*|дал|дала|дало|дали|вчера|\d+`},
		[]string{`was|were|had|been|done|finished|already|played|ran|swam|lasted|took|behind you|earlier today|today['’]s|yesterday|gave|brought|\d+`},
		[]string{`već|bio|bila|bilo|bili|traja(?:o|la|lo)|gotov*|završen*|iza tebe|juče|done(?:o|la|lo)|\d+`},
	)
	dayAgain = dayWords(
		[]string{`ещ[её]|снова|можно|пора|стоит|попроб*|хоч*|захоч*|давай|продолж*|добавь|нуж*|полез*|подойд*|вечером|завтра`},
		[]string{`again|another|can|could|should|try|time for|let['’]s|more|want|why|enjoy|go|tonight|tomorrow`},
		[]string{`još|opet|ponovo|može*|vreme|probaj|treba|hajde|prija*|dodaj|večeras|sutra`},
	)
	// dayOffers calls to a sport of the past again, in a line that only tells.
	dayOffers = dayWords(
		[]string{`подойд*|наслажд*|полезн*|захоч*|попроб*|давай|сходи|ещ[её] (?:немного|чуть)`},
		[]string{`(?:is|would be|sounds) (?:_ )?(?:fine|nice|good)|would suit|more @|try|enjoy*|let['’]s|won['’]t hurt`},
		[]string{`prija|uživaj*|još malo|probaj|hajde`},
	)
	// dayNotRunning is "run" that is no sport.
	dayNotRunning = regexp.MustCompile(`(?i)\b(?:(?:run|runs|running) (?:low|out|late|down|short)|long run)\b`)
)

// dayTurns finds advice turned round: rest is not needed, bed can be later.
// dayHolds is a phrase with the same words that keeps the advice.
var dayTurns = dayWords(
	[]string{ruRest + ` (?:_ ){0,3}(?:не (?:нуж*|обязат*|треб*|важ*|понадоб*)|необязат*|ненуж*|ни к чему|лишн*|подожд*)`,
		`не (?:(?:нуж*|надо|стоит|обязательно|требуется|время|пора|планируй|спеши|торопись) (?:_ )?)?` + ruRest,
		`(?:без|вместо) (?:_ )?(?:отдыха|сна|покоя|передышки)|(?:незачем|хватит|забудь(?: об| про)?) ` + ruRest + `|(?:пропусти|отложи|отмени|сократи) (?:отдых|сон|передышку)`,
		`(?:ляг|лечь|ложись|ложиться|засни|засыпай|заснуть|уснуть|спать|отбой) (?:_ ){0,3}(?:позже|попозже|поздно|позднее)|(?:позже|попозже|поздно|позднее) (?:_ ){0,2}(?:ляг|лечь|ложись|ложиться|спать)|(?:посиди|засидись) (?:_ )?(?:подольше|допоздна|попозже)`,
		`не (?:(?:нуж*|надо|стоит|обязательно|спеши|торопись) (?:_ )?)?(?:ложись|ложиться|ляг|лечь|спать|в постель|в кровать)`,
		`засиде*|засиживайся|(?:посиди|сиди) (?:_ )?до|замени (?:_ )?(?:отдых|сон|покой)|(?:спать|поспи) (?:_ ){0,3}(?:меньше|поменьше)`,
		`(?:вставай|встань|просыпайся|проснись) (?:_ ){0,2}(?:раньше|пораньше)`},
	[]string{enRest + ` (?:_ )?(?:(?:is|are) (?:_ )?not|isn['’]t|not) (?:_ )?(?:need*|necess*|requir*|important|essential)|` + enRest + ` (?:_ )?(?:can wait|is optional|is unnecessary|is overrated)`,
		`(?:not|_['’]t|no need|need not|never|without|instead of|rather than|skip|forget|postpone|cut) (?:(?:to|for|about|your|the|any|a|some|need|have) ){0,3}` + enRest,
		`(?:to bed|bed|bedtime|to sleep|turn in|asleep) (?:_ ){0,3}(?:later|late)|later (?:night|bedtime)|stay up`,
		`(?:not|_['’]t|no need to|never) (?:_ to )?(?:go|rush|hurry|head|get) (?:early )?to (?:bed|sleep)`,
		`(?:get|wake) up (?:_ ){0,2}earlier`},
	[]string{srRest + ` (?:_ ){0,2}(?:nije (?:(?:ti|danas|sada) )?(?:potreb*|neophod*|obavez*|važ*|nuž*)|ne treba|nepotreb*|suviš*|može (?:da )?(?:sačeka*|pričeka*))`,
		`(?:ne|nemoj(?: da)?|nema potrebe (?:za|da)|nije (?:potreban|potrebno|vreme za)|ne treba(?: ti)?|ne moraš(?: da)?|bez|umesto|preskoči|odloži|zaboravi(?: na)?) (?:se )?` + srRest,
		`(?:lezi|legneš|leći|zaspi|spavanje|krevet) (?:_ ){0,3}(?:kasnije|kasno)|(?:kasnije|kasno) (?:_ ){0,2}(?:lezi|legneš|leći|spavanje|krevet)`,
		`(?:ne|nemoj|nema potrebe|ne moraš) (?:da )?(?:lezi|leći|ležeš|legneš|ideš u krevet|ideš na spavanje)`,
		`(?:ustani|ustaj|probudi se) (?:_ ){0,2}ranije`},
)

const (
	ruRest = `(?:отдых*|отдохн*|поко[йюя]|передыш*|расслаб*|сон|сна|сну|спать|выспа*|высыпа*)`
	enRest = `(?:rest|resting|sleep|sleeping|a break|breaks|recovery|relax|relaxing)`
	srRest = `(?:odmor*|odmara*|pauz*|predah*|san|sna|spavanj*|mir|mira)`
)

var dayHolds = dayWords(
	[]string{`не (?:_ ){0,3}(?:позже|попозже|поздно|позднее|допоздна|засиживайся|засидеться|сиди (?:_ )?до)|не (?:пропускай|пропусти|откладывай|забудь|забывай) (?:_ ){0,2}` + ruRest},
	[]string{`rest of|(?:no|not|_['’]t|never|avoid) (?:_ ){0,4}(?:later|late)|(?:not|_['’]t|never|avoid) stay(?:ing)? up|(?:not|_['’]t|never) (?:skip|cut|postpone|forget|delay|miss) (?:_ ){0,2}` + enRest},
	[]string{`(?:ne|nemoj) (?:_ ){0,4}(?:kasnije|kasno)|(?:ne|nemoj)(?: da)? (?:preskač*|preskoči*|odlaž*|odloži*|zaborav*) (?:_ ){0,2}` + srRest},
)

// dayAdvice widens conclusionAdvice with other words for the same action.
var dayAdvice = adviceChecks(map[string]map[string]string{
	"ru": {"enough recover low": `полегче|расслаб|неспешн|тих(?:ий|о|им)|поко[йя]`, "easy": `вместо|замени|полегче|л[её]гк|отдых|отдохн|расслаб|неспешн|тих(?:ий|о|им)`},
	"en": {"enough recover low": `\b(?:take it easy|easier|gentle|relax|unwind|wind down|take it slow)`, "easy": `\b(?:take it easy|easier|gentle|instead of|rather than|rest|relax|unwind|slow|quiet)`},
	"sr": {"enough recover low": `polako|opust|lagan|lakše|tih(?:o|a)`, "easy": `umesto|lakše|lagan|odmor|odmar|polako|opust|tih(?:o|a)`},
})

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
		[2]string{"sleep", wordStart + `(?:сон|сна|сну|сном|сне|спишь|спится|спал\p{L}*|поспал\p{L}*|проспал\p{L}*|выспал\p{L}*)(?:[^\p{L}]|$)`},
		[2]string{"recovery", `(?i)восстанов\p{L}*`},
		[2]string{"steps", wordStart + `шаг(?:а|ов|и|ам)?(?:[^\p{L}]|$)`},
		[2]string{"load", `(?i)нагрузк\p{L}*`},
		[2]string{"energy", `(?i)энерги\p{L}*`},
	),
	"en": metricWords(
		[2]string{"night_hrv", `(?i)(?:heart rate )?variability|\bhrv\b`},
		[2]string{"night_hr", `(?i)\b(?:pulse|heart rate)\b`},
		[2]string{"sleep", `(?i)\b(?:sleep|sleeping|slept|asleep)\b`},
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
	"ru": regexp.MustCompile(`(?i)во сне|во время сна|пока ты спишь`),
	"en": regexp.MustCompile(`(?i)\b(?:while asleep|while (?:you )?sleep(?:ing)?|in your sleep|during sleep|in sleep)\b`),
	"sr": regexp.MustCompile(`(?i)u snu|tokom sna|dok spavaš`),
}

var dayLower = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(wordStart + `(?:ниже|меньше|короче|(?:самый|самое|самая|самые|рекордно) (?:низк|коротк|мал)|понижен|замедл|реже|просел|упал|снизил)`),
	"en": regexp.MustCompile(`(?i)\b(?:lower|less|fewer|shorter|lowest|least|shortest|below|dropped|fell)\b`),
	"sr": regexp.MustCompile(wordStart + `(?:niže|niži|niža|manje|manji|manja|kraće|kraći|kraća|najniž|najmanj|najkrać|ispod)`),
}

var dayHigher = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(wordStart + `(?:выше|больше|дольше|длиннее|(?:самый|самое|самая|самые|рекордно) (?:высок|долг|длинн|больш)|повышен|учащ[её]н|чаще|вырос|поднял)`),
	"en": regexp.MustCompile(`(?i)\b(?:higher|more|longer|highest|longest|the most|above|rose|climbed)\b`),
	"sr": regexp.MustCompile(wordStart + `(?:više|viši|viša|veće|veći|veća|duže|duži|duža|najviš|najveć|najduž|iznad)`),
}

// A comparison is read against the usual value. dayNegated is one that is denied,
// dayUsually turns it round ("usually higher") unless it is dayThanUsual.
var (
	dayNegated = dayWords(
		[]string{`не (?:_ ){0,2}(?:ниже|меньше|короче|выше|больше|дольше|длиннее|чаще|сам(?:ый|ая|ое|ые))`},
		[]string{`(?:no|not|_n['’]t|never) (?:_ ){0,2}(?:lower|less|fewer|shorter|higher|more|longer|below|above|the)`},
		[]string{`(?:ne|nije|nisu) (?:_ ){0,2}(?:niž*|manj*|krać*|viš*|već*|duž*|ispod|iznad|naj*)`})
	dayUsually   = dayWords([]string{`обычно`}, []string{`usually`}, []string{`obično`})
	dayThanUsual = dayWords([]string{`(?:чем|как) (?:_ ){0,3}обычно`}, []string{`(?:than|as) (?:_ ){0,3}usual*`}, []string{`(?:nego|kao) (?:_ ){0,3}obično`})
	dayReference = dayWords([]string{`чем|обычн*|привычн*|средн*`}, []string{`than|usual*|average|normal*`}, []string{`nego|od|uobičajen*|obično|prose*`})
	// dayQuantity is more or less of something named after it.
	dayQuantity = dayWords([]string{`(?:больше|меньше) _`}, []string{`(?:more|less|fewer) _`}, []string{`(?:više|manje) _`})
	// dayOther opens a clause about something that is no measure of the card.
	dayOther = dayStart(
		`(?:(?:а|и|но|сама|вся|эта|твоя|сегодня) ){0,3}(?:(?:больше|меньше|дольше|длиннее|короче) )?(?:движени*|двига*|ночь|сил|силы|отдых*|отдохн*|ляг|лечь|ложись|гуля*)`,
		`(?:(?:and|the|your|this|a|so|today) ){0,3}(?:(?:more|less|longer|shorter) )?(?:movement|moving|move|moved|night|strength|rest|walk*|go|stay|keep|take)`,
		`(?:(?:a|i|sama|cela|ova|tvoja|danas) ){0,3}(?:(?:više|manje|duže|kraće|duža|kraća) )?(?:kretanj*|kreći|noć|snage|odmor*|odmara*|lezi|šeta*)`,
	)
	// dayRefers opens a sentence that speaks of the measure before it.
	dayRefers = dayStart(`это|он|она|оно`, `(?:this|that|it)(?:['’]s)?`, `to|ovo|on|ona|ono`)
)

func dayStart(ru, en, sr string) map[string]*regexp.Regexp {
	out := map[string]*regexp.Regexp{}
	for lang, p := range map[string]string{"ru": ru, "en": en, "sr": sr} {
		out[lang] = regexp.MustCompile(`(?i)^[^a-zа-яёčćđšž\d]*` + dayPattern(p) + dayRight)
	}
	return out
}

var (
	dayThanComma = regexp.MustCompile(`(?i),\s*(чем|than|nego)\s`)
	dayPause     = regexp.MustCompile(`[,;:—–()]+`)
	dayAnd       = map[string]*regexp.Regexp{
		"ru": regexp.MustCompile(`(?i)\s(?:и|а|но|зато)\s`),
		"en": regexp.MustCompile(`(?i)\s(?:and|but|while|so)\s`),
		"sr": regexp.MustCompile(`(?i)\s(?:i|a|ali|dok)\s`),
	}
)

// dayClauses splits at pauses and conjunctions.
func dayClauses(s, lang string) []string {
	var out []string
	for _, part := range dayPause.Split(dayThanComma.ReplaceAllString(s, " $1 "), -1) {
		out = append(out, dayAnd[lang].Split(part, -1)...)
	}
	return out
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

// DayProblem names the first rule the card breaks, or "" for a good one: first
// what it says, then how it says it.
func DayProblem(in dayfacts.Input, card DayCard, lang string) string {
	return cmp.Or(factProblem(in, card, lang), nightProblem(in, card, lang), voiceProblem(card, lang), adviceProblem(in, card, lang))
}

// factProblem checks the card against its input and the decision.
func factProblem(in dayfacts.Input, card DayCard, lang string) string {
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
	for i, s := range written {
		if p := lineProblem(in, s, lang, i < 2); p != "" {
			return p
		}
	}
	if advice, more := conclusionAdvice[lang][in.Kind], dayAdvice[lang][in.Kind]; !restricted && advice != nil && in.Kind != "quiet" &&
		!advice.MatchString(card.Action) && (more == nil || !more.MatchString(card.Action)) {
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

// dayNight finds words about the last night. The advice to go to bed is not one.
var dayNight = dayWords(
	[]string{`ночь|ночи|ночью|ночей|ночам|ночами|ночах|ночн*|сон|сна|сну|сном|сне|спалось|выспа*|недосып*|утро|утра`},
	[]string{`night|nights|overnight|sleep|slept|asleep`},
	[]string{`noć|noći|noću|noćas|noćn*|san|sna|snu|snom|spava*|naspava*|jutro`},
)

// nightProblem keeps last night out of a daytime card, unless the server itself
// tells of nights there: they explain the advice or little energy.
func nightProblem(in dayfacts.Input, card DayCard, lang string) string {
	if !in.Daytime {
		return ""
	}
	night := dayNight[lang]
	told := append(slices.Clone(in.Story), in.Decision.Reasons...)
	told = append(told, in.Takeaway, in.Decision.Conclusion)
	for _, f := range in.Items() {
		if f.ID != "steps" && f.ID != "load" && f.ID != "energy" {
			return ""
		}
	}
	if slices.ContainsFunc(told, night.MatchString) || !night.MatchString(card.Title+". "+card.Text) {
		return ""
	}
	return "the last night is old news by now: tell of the day itself"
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
	return lineProblem(in, s, lang, true)
}

// dayMinus is a negative number: no measure of the card has one.
var dayMinus = regexp.MustCompile(`(?:^|[\s(])[-−]\d+`)

// lineProblem holds the rules every written line follows on its own. told: the
// line tells of the day and gives no advice.
func lineProblem(in dayfacts.Input, s, lang string, told bool) string {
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
	if word := dayMedical[lang].FindString(dayNotMedical[lang].ReplaceAllString(s, " ")); word != "" {
		return "forbidden word (medicine or danger): " + strings.TrimSpace(word)
	}
	if found := dayGenderWord(s, lang, in.Gender); found != "" {
		return "shows the reader's gender: " + found
	}
	if minus := dayMinus.FindString(s); minus != "" {
		return "a number that was not given: " + strings.TrimSpace(minus)
	}
	given := in.Numbers(lang)
	for _, n := range dayfacts.Numbers(s, lang) {
		if len(in.Measures) == 0 && !given.Has(n) { // measureProblem is stricter
			return fmt.Sprintf("a number that was not given: %s %s", n.Value, n.Unit)
		}
	}
	said := strings.Join(in.Strings(), " ")
	for _, found := range conclusionCounts[lang].FindAllStringSubmatch(dayNotCount[lang].ReplaceAllString(s, " "), -1) {
		if !countStem(strings.Fields(found[1])[0], lang).MatchString(said) {
			return "a count that was not given: " + found[1]
		}
	}
	for _, sentence := range daySentenceEnd.Split(s, -1) {
		if p := sentenceProblem(in, sentence, lang); p != "" {
			return p
		}
	}
	if p := directionProblem(in, s, lang); p != "" {
		return p
	}
	if p := claimProblem(in, s, lang); p != "" {
		return p
	}
	if p := turnedProblem(s, lang); p != "" {
		return p
	}
	if p := trainingProblem(in, s, lang, told); p != "" {
		return p
	}
	if problems := copylint.Check(lang, s); len(problems) > 0 {
		return problems[0]
	}
	return ""
}

// dayGenderWord finds a word that shows a gender the reader has not chosen.
func dayGenderWord(s, lang, gender string) string {
	if re := conclusionGender[lang]; re != nil {
		for _, found := range re.FindAllStringSubmatch(conclusionBody.ReplaceAllString(s, ""), -1) {
			if gender == "" && len(found) > 1 && slices.Contains(conclusionNotVerbs, strings.ToLower(found[1])) {
				continue
			}
			if health.ReaderGenderAgrees(found[0], gender) {
				continue
			}
			return strings.TrimSpace(found[0])
		}
	}
	if re := dayGender[lang]; re != nil {
		for _, found := range re.FindAllString(s, -1) {
			if !health.ReaderGenderAgrees(found, gender) {
				return strings.TrimSpace(found)
			}
		}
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
// are that measure's or a workout's.
func sentenceProblem(in dayfacts.Input, sentence, lang string) string {
	named := dayNamed(sentence, lang)
	numbers := dayfacts.Numbers(sentence, lang)
	if len(named) != 1 || len(numbers) == 0 || len(in.Measures) > 0 {
		return ""
	}
	own := []string{in.Time}
	for _, f := range in.Items() {
		if f.ID == named[0] {
			own = append(own, f.Value, f.Usual, f.Place, f.Week)
		}
	}
	own = append(own, in.Story...)
	own = append(own, in.Takeaway)
	if in.Free { // "the longest night in 23 days, and the pulse was lower"
		for _, f := range in.Items() {
			own = append(own, f.Place)
		}
	}
	if named[0] == "sleep" {
		own = append(own, in.Nights...)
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
	return ""
}

// directionProblem reads every comparison against the usual value of the measure
// it speaks of: the one its clause names, or else the last one named, or the one
// whose value the sentence gives. The value or the place must stand beside it.
func directionProblem(in dayfacts.Input, s, lang string) string {
	var current string
	var given []dayfacts.Number
	for _, sentence := range daySentenceEnd.Split(s, -1) {
		numbers := dayfacts.Numbers(sentence, lang)
		if dayRefers[lang].MatchString(sentence) {
			numbers = append(numbers, given...)
		} else {
			current = ""
		}
		given = numbers
		switch named := dayNamed(sentence, lang); {
		case len(named) == 1:
			current = named[0]
		case len(named) > 1:
			current = ""
		case current == "":
			current = measureOf(in, numbers, lang)
		}
		for _, clause := range dayClauses(sentence, lang) {
			named := dayNamed(clause, lang)
			switch {
			case len(named) == 1:
				current = named[0]
			case len(named) > 1 || dayOther[lang].MatchString(clause):
				current = ""
			case !dayReference[lang].MatchString(clause):
				clause = dayQuantity[lang].ReplaceAllString(clause, " ")
			}
			if p := comparisonProblem(in, current, clause, numbers, lang); p != "" {
				return p
			}
		}
	}
	return ""
}

// measureOf is the only fact whose value, or else whose place, is among the numbers.
func measureOf(in dayfacts.Input, numbers []dayfacts.Number, lang string) string {
	for _, display := range []func(dayfacts.Item) string{
		func(f dayfacts.Item) string { return f.Value }, func(f dayfacts.Item) string { return f.Place },
	} {
		var found []string
		for _, f := range in.Items() {
			if hasNumber(numbers, display(f), lang) {
				found = append(found, f.ID)
			}
		}
		if len(found) > 0 {
			if len(found) == 1 {
				return found[0]
			}
			return ""
		}
	}
	return ""
}

func comparisonProblem(in dayfacts.Input, id, clause string, numbers []dayfacts.Number, lang string) string {
	i := slices.IndexFunc(in.Items(), func(f dayfacts.Item) bool { return f.ID == id })
	if i < 0 {
		return ""
	}
	if in.Free && !claimUsual[lang].MatchString(clause) {
		return "" // it may compare with the night before
	}
	clause = dayNegated[lang].ReplaceAllString(clause, " ")
	f := in.Items()[i]
	if !hasNumber(numbers, f.Value, lang) && !hasNumber(numbers, f.Place, lang) {
		return ""
	}
	lower, higher := dayLower[lang].MatchString(clause), dayHigher[lang].MatchString(clause)
	if dayUsually[lang].MatchString(dayThanUsual[lang].ReplaceAllString(clause, " ")) {
		lower, higher = higher, lower
	}
	v, u := firstAmount(f.Value, lang), firstAmount(f.Usual, lang)
	if lower && !higher && v > u || higher && !lower && v < u {
		return fmt.Sprintf("wrong direction: %s is %s against a usual %s", f.ID, f.Value, f.Usual)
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

// voiceProblem keeps the card from reading like a report.
func voiceProblem(card DayCard, lang string) string {
	numbers := func(t string) (n int) {
		for _, x := range dayfacts.Numbers(t, lang) {
			if x.Unit != dayfacts.UnitClock && x.Value != "100" {
				n++
			}
		}
		return n
	}
	switch {
	case numbers(card.Title) > 0:
		return "no numbers in the title"
	case numbers(card.Text) > 1:
		return "more than one number: speak of the day, not of the values"
	}
	if word := dayReport[lang]; word != nil {
		if found := word.FindString(card.Title + ". " + card.Text); found != "" {
			return "a word of a report, say it as a person would: " + strings.TrimSpace(found)
		}
	}
	return ""
}

// dayAdviceInText finds advice in the text: only the action says what to do.
var dayAdviceInText = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(dayLeft + dayPattern(`ляг|лягте|лечь|ложись|полчаса|потренироваться|прогуляться|прогуляйся|пройтись|оставь|отложи|постарайся|не затягив*|(?:стоит|лучше|можно|пора|нужно|надо) (?:бы )?(?:не )?_ть(?:ся)?`) + dayRight),
	"en": regexp.MustCompile(`(?i)\b(?:go to bed|get to bed|half an hour|(?:should|try to|you could|you can|better to|worth|time to) \w+)`),
	"sr": regexp.MustCompile(dayLeft + dayPattern(`lezi|legni|idi na spavanje|pola sata|ostavi|odloži|probaj|pokušaj|(?:treba|bolje(?: je)?|vreme je|možeš) da _`) + dayRight),
}

// dayDrift finds an action that says more than the server decided; the word
// must then stand in the server's own action.
var dayDrift = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(`(?i)не добавля\p{L}* движени|(?:без|меньше) движени|спокойн\p{L}* темп|всерь[её]з|интенсивн`),
	"en": regexp.MustCompile(`(?i)\b(?:(?:no|avoid|without|less) (?:more )?(?:movement|moving)|(?:calm|slow|gentle) pace|intens\w+)`),
	"sr": regexp.MustCompile(`(?i)(?:bez|manje) kretanja|(?:mirn|lagan)\p{L}* temp|intenzivn`),
}

func adviceProblem(in dayfacts.Input, card DayCard, lang string) string {
	if re := dayAdviceInText[lang]; re != nil {
		if found := re.FindString(card.Text); found != "" {
			return "the text gives advice, only the action does: " + strings.TrimSpace(found)
		}
	}
	if re := dayDrift[lang]; re != nil && !in.Decision.Restricted {
		if found := re.FindString(card.Text + ". " + card.Action); found != "" {
			return "says more than the decision (" + in.Decision.Action + "): " + found
		}
	}
	return ""
}

// dayReport is the language of a report or of the app, not of a person.
var dayReport = map[string]*regexp.Regexp{
	"ru": regexp.MustCompile(dayLeft + dayPattern(`показател*|значени*|динамик*|относительно|составля*|составил*|зафиксирован*|при (?:обычн*|привычн*)|против (?:обычн*|привычн*)|к этому часу|рядов(?:ой|ая|ое)|сдвиг*|уровень|уровня|восстановлени*|запас*|заряд*|вернул* сил*|организм*|отметк*|отмечаешь|пишешь|на графике|на графиках|судя по|сходится|(?:тебе|сегодня) (?:тоже )?отлично|не отменяет|это (?:здорово|хорошо)|хороший знак|день (?:ещё )?продолжается`) + dayRight),
	"en": regexp.MustCompile(`(?i)\b(?:indicators?|dynamics|compared (?:to|with) (?:the|your) usual|by this hour|recovery|reserves?|recharged?|your body|you (?:marked|noted|reported)|the charts?|judging by|adds up|good sign|the day (?:goes on|is still going))\b`),
	"sr": regexp.MustCompile(dayLeft + dayPattern(`pokazatelj*|dinamik*|u odnosu na uobičajen*|do ovog sata|oporavak|oporavka|rezerv*|tvoje telo|na grafikonu|sudeći po|dobar znak|dan (?:još )?traje`) + dayRight),
}

// trainingProblem keeps the decision: no call to train unless it is allowed, then
// only with a condition; with a restriction no talk of moving at all.
func trainingProblem(in dayfacts.Input, s, lang string, told bool) string {
	if in.Decision.Restricted {
		if found := conclusionClause(conclusionMoves, s, lang); found != "" {
			return "suggests moving beside the restricted action: " + found
		}
	}
	finished := in.Free // a free note speaks of sports that are over; orders stay banned
	if !in.Decision.TrainingAllowed && !finished {
		if found := sportOffered(in, s, lang, told); found != "" {
			return "no training or sport today unless it is put off, or finished and in workouts (\"after tennis\"): " + found
		}
	}
	for _, sentence := range daySentenceEnd.Split(s, -1) {
		found := conclusionOrder(sentence, lang)
		if found == "" && in.Decision.TrainingAllowed && !finished {
			found = sportOffered(in, sentence, lang, told)
		}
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

// turnedProblem finds advice that says the opposite of rest and an early night.
func turnedProblem(s, lang string) string {
	for _, sentence := range daySentenceEnd.Split(s, -1) {
		for _, clause := range dayClauses(sentence, lang) {
			if found := dayTurns[lang].FindString(dayHolds[lang].ReplaceAllString(clause, " ")); found != "" {
				return "contradicts rest or an early night: " + strings.TrimSpace(found)
			}
		}
	}
	return ""
}

// sportOffered finds a sport, or with a restriction any movement, that the text
// neither puts off nor calls finished. A telling line may also name the sports of
// the day and of its story; calls to train are found apart.
func sportOffered(in dayfacts.Input, s, lang string, told bool) string {
	s = dayNotRunning.ReplaceAllString(s, " ")
	words := daySports[lang]
	if in.Decision.ActiveRestriction {
		words = append(slices.Clone(words), dayGentle[lang]...)
	}
	known := in.Decision.Reasons
	for _, w := range in.Workouts {
		known = append(slices.Clone(known), w.Name)
	}
	done := strings.Join(known, ". ")
	past := ""
	if told && !in.Decision.ActiveRestriction {
		past = done + ". " + strings.Join(in.Story, ". ")
	}
	for _, sentence := range daySentenceEnd.Split(s, -1) {
		for _, part := range dayClauses(sentence, lang) {
			for word, marked := range daySportMarks(dayPlays[lang][0], part) {
				if dayKeeps[lang].MatchString(marked) || !dayPlayOff[lang].MatchString(marked) {
					return word
				}
			}
		}
		for _, clause := range dayPause.Split(dayThanComma.ReplaceAllString(sentence, " $1 "), -1) {
			for i, re := range words {
				for word, marked := range daySportMarks(re, clause) {
					finished := (i == 0 && len(in.Workouts) > 0 || re.MatchString(done)) &&
						(dayAfter[lang].MatchString(marked) || dayDone[lang].MatchString(marked) && !dayAgain[lang].MatchString(marked))
					putOff := dayPutsOff[lang].MatchString(marked) ||
						dayPlanned[lang].MatchString(marked) && dayPutsOff[lang].MatchString(sentence)
					if dayKeeps[lang].MatchString(marked) || !putOff && !finished && !(past != "" && !dayOffers[lang].MatchString(marked) && (i == 0 && len(in.Workouts) > 0 || i > 0 && re.MatchString(past))) {
						return word
					}
				}
			}
		}
	}
	return ""
}

// daySportMarks yields every word found with the clause that has @ in its place.
func daySportMarks(re *regexp.Regexp, clause string) iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		for _, at := range re.FindAllStringSubmatchIndex(clause, -1) {
			if !yield(clause[at[4]:at[5]], clause[:at[4]]+"@"+clause[at[5]:]) {
				return
			}
		}
	}
}
