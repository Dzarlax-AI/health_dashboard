package dayfacts

import (
	"fmt"
	"math"
)

// nightPulse is how many beats from the usual make the pulse in sleep differ;
// nightsShown is how many nights the writer sees.
const (
	nightPulse  = 3.0
	nightsShown = 7
)

type nightWords struct {
	rested, unrested, shortRun, shortOnce, caughtUp, long, usual string // the night
	good, bad, mixed, asEver, shortCalm, longTense               string // how the body came out of it
}

var nightTakeaways = map[string]nightWords{
	"ru": {
		rested: "похоже, эта ночь дала хорошо отдохнуть: она длинная, и пульс во сне ниже обычного", unrested: "похоже, эта ночь дала мало отдыха: она короткая, и пульс во сне выше обычного",
		shortRun: "сна не хватает не первый день: коротких ночей подряд %d", shortOnce: "сна было меньше обычного, но это одна такая ночь", caughtUp: "похоже, эта ночь добирала сон после короткой", long: "сна было больше обычного", usual: "обычная ночь, сна столько же, как всегда",
		good: "похоже, тело хорошо отдохнуло", bad: "похоже, тело ещё не отдохнуло", mixed: "ясного вывода нет: пульс и вариабельность говорят о разном", asEver: "похоже, тело отдохнуло как обычно",
		shortCalm: "ночь короткая, но пульс спокойный: похоже, тело всё же отдохнуло", longTense: "ночь длинная, но пульс выше обычного: похоже, тело отдохнуло не до конца",
	},
	"en": {
		rested: "it seems this night gave a good rest: it was long, with a lower pulse in sleep than usual", unrested: "it seems this night gave little rest: it was short, with a higher pulse in sleep than usual",
		shortRun: "sleep has been short for more than one day: short nights in a row: %d", shortOnce: "there was less sleep than usual, but it is a single such night", caughtUp: "it seems this night made up for a short one", long: "there was more sleep than usual", usual: "an ordinary night, as much sleep as always",
		good: "it seems the body is well rested", bad: "it seems the body is not rested yet", mixed: "no clear conclusion: pulse and variability say different things", asEver: "it seems the body rested as usual",
		shortCalm: "a short night, but a calm pulse: it seems the body rested all the same", longTense: "a long night, but a higher pulse than usual: it seems the body is not fully rested",
	},
	"sr": {
		rested: "izgleda da je ova noć donela dobar odmor: duga je, a puls u snu niži nego obično", unrested: "izgleda da je ova noć donela malo odmora: kratka je, a puls u snu viši nego obično",
		shortRun: "sna nedostaje već neko vreme: kratkih noći zaredom %d", shortOnce: "sna je bilo manje nego obično, ali to je jedna takva noć", caughtUp: "izgleda da je ova noć nadoknadila kratku", long: "sna je bilo više nego obično", usual: "obična noć, sna koliko i uvek",
		good: "izgleda da se telo dobro odmorilo", bad: "izgleda da se telo još nije odmorilo", mixed: "nema jasnog zaključka: puls i varijabilnost govore različito", asEver: "izgleda da se telo odmorilo kao obično",
		shortCalm: "noć je kratka, ali je puls miran: izgleda da se telo ipak odmorilo", longTense: "noć je duga, ali je puls viši nego obično: izgleda da se telo nije sasvim odmorilo",
	},
}

// nightTakeaway is the conclusion of the note of the night or of the recovery.
// load is its direction: -1 rested, 1 not rested, 0 neither.
func nightTakeaway(m Material, section, lang string) (string, int) {
	w := nightTakeaways[lang]
	facts := map[string]Fact{}
	for _, f := range m.Facts {
		if f.Metric != "sleep" || !m.NightPartial {
			facts[f.Metric] = f
		}
	}
	apart := func(metric string, by float64) (int, bool) {
		f, ok := facts[metric]
		if d := f.Value - f.Usual; ok && f.Usual > 0 && math.Abs(d) >= by {
			return int(math.Copysign(1, d)), true
		}
		return 0, ok
	}
	length, slept := apart("sleep", nightApart)
	pulse, beat := apart("night_hr", nightPulse)
	variability, varied := apart("night_hrv", 0.1*facts["night_hrv"].Usual)
	if section == "sleep" {
		switch {
		case !slept:
			return "", 0
		case length < 0 && pulse > 0:
			return w.unrested, 1
		case length > 0 && pulse < 0:
			return w.rested, -1
		case length < 0:
			run := 0
			for h, ok := m.Story.Nights[0]; ok && h <= facts["sleep"].Usual-nightApart; h, ok = m.Story.Nights[run] {
				run++
			}
			if run >= 2 {
				return fmt.Sprintf(w.shortRun, run), 1
			}
			return w.shortOnce, 0
		case length > 0:
			if before, ok := m.Story.Nights[1]; ok && before <= facts["sleep"].Usual-nightApart {
				return w.caughtUp, 0
			}
			return w.long, 0
		}
		return w.usual, 0
	}
	switch {
	case !beat:
		return "", 0
	case varied && pulse*variability > 0:
		return w.mixed, 0
	case pulse > 0 && length > 0:
		return w.longTense, 1
	case pulse > 0 || pulse == 0 && variability < 0 && length < 0:
		return w.bad, 1
	case length < 0 && pulse < 0:
		return w.shortCalm, 0
	case pulse < 0:
		return w.good, -1
	case variability == 0 && length == 0:
		return w.asEver, 0
	}
	return "", 0
}

// nights lists the length of the latest nights, the newest first; it stops at the
// first night without data, so that a place in the list is a day.
func (l *languageWords) nights(m Material) []string {
	if m.NightPartial {
		return nil
	}
	var out []string
	for ago := range nightsShown {
		h, ok := m.Story.Nights[ago]
		if !ok {
			break
		}
		out = append(out, l.duration(h*60))
	}
	return out
}
