package dayfacts

import "fmt"

// sessionWords say what a workout comes to beside the earlier ones of its kind.
// %s is "usual" or "last time".
type sessionWords struct {
	usual, last                                             string
	brisk, quickEasy, slowCalm, slowHard, slowSame          string
	paceHard, paceEasy                                      string
	bothMore, harder, shortHard, longCalm, calmer, bothLess string
	longer, longSame, same, shorter, shortSame              string
	onlyLonger, onlySame, onlyShorter                       string
}

var sessionTakeaways = map[string]sessionWords{
	"ru": {
		usual: "обычно", last: "в прошлый раз",
		brisk: "тренировка интенсивнее, чем %s: темп быстрее и пульс выше", quickEasy: "похоже, быстрый темп дался легко: он быстрее, чем %s, а пульс не вырос",
		slowCalm: "тренировка спокойнее, чем %s: и темп, и пульс ниже", slowHard: "похоже, далось тяжелее, чем %s: темп медленнее, а пульс выше",
		slowSame: "темп медленнее, чем %s, но легче от этого не стало: пульс такой же",
		paceHard: "похоже, тот же темп дался тяжелее, чем %s: пульс выше", paceEasy: "похоже, тот же темп дался легче, чем %s: пульс ниже",
		bothMore: "нагрузка заметно больше, чем %s: и дольше, и интенсивнее", harder: "тренировка интенсивнее, чем %s, при той же длине", shortHard: "коротко, но интенсивнее, чем %s",
		longCalm: "дольше, но спокойнее, чем %s", calmer: "тренировка спокойнее, чем %s, при той же длине", bothLess: "лёгкая тренировка: и короче, и спокойнее, чем %s",
		longer: "нагрузка больше, чем %s, за счёт длины, а не интенсивности", longSame: "дольше, чем %s, но нагрузка не больше", same: "нагрузка такая же, как %s",
		shorter: "нагрузка меньше, чем %s: вышло короче, а пульс такой же", shortSame: "короче, чем %s, но нагрузка не меньше",
		onlyLonger: "нагрузка больше, чем %s, за счёт длины", onlySame: "по длине нагрузка такая же, как %s", onlyShorter: "нагрузка меньше, чем %s: вышло короче",
	},
	"en": {
		usual: "usual", last: "last time",
		brisk: "a more intense workout than %s: a quicker pace and a higher pulse", quickEasy: "the quick pace seems to have come easily: quicker than %s with no higher pulse",
		slowCalm: "a calmer workout than %s: both pace and pulse lower", slowHard: "it seems to have been harder than %s: a slower pace and a higher pulse",
		slowSame: "slower than %s, but no easier: the pulse was the same",
		paceHard: "the same pace seems to have been harder than %s: a higher pulse", paceEasy: "the same pace seems to have been easier than %s: a lower pulse",
		bothMore: "a clearly bigger load than %s: both longer and more intense", harder: "more intense than %s at the same length", shortHard: "short but more intense than %s",
		longCalm: "longer but calmer than %s", calmer: "calmer than %s at the same length", bothLess: "an easy workout: shorter and calmer than %s",
		longer: "a bigger load than %s through length, not intensity", longSame: "longer than %s, but no bigger load", same: "the same load as %s",
		shorter: "a smaller load than %s: it was shorter, with the same pulse", shortSame: "shorter than %s, but no smaller load",
		onlyLonger: "a bigger load than %s through length", onlySame: "by its length the same load as %s", onlyShorter: "a smaller load than %s: it was shorter",
	},
	"sr": {
		usual: "obično", last: "prošli put",
		brisk: "trening je intenzivniji nego %s: tempo je brži i puls viši", quickEasy: "izgleda da je brz tempo išao lako: brži je nego %s, a puls nije porastao",
		slowCalm: "trening je mirniji nego %s: i tempo i puls su niži", slowHard: "izgleda da je bilo teže nego %s: tempo sporiji, a puls viši",
		slowSame: "sporije nego %s, ali ne i lakše: puls je isti",
		paceHard: "izgleda da je isti tempo bio teži nego %s: puls je viši", paceEasy: "izgleda da je isti tempo bio lakši nego %s: puls je niži",
		bothMore: "opterećenje je primetno veće nego %s: i duže i intenzivnije", harder: "intenzivnije nego %s, uz isto trajanje", shortHard: "kratko, ali intenzivnije nego %s",
		longCalm: "duže, ali mirnije nego %s", calmer: "mirnije nego %s, uz isto trajanje", bothLess: "lak trening: i kraći i mirniji nego %s",
		longer: "opterećenje je veće nego %s po trajanju, a ne po intenzitetu", longSame: "duže nego %s, ali opterećenje nije veće", same: "opterećenje je isto kao %s",
		shorter: "opterećenje je manje nego %s: bilo je kraće, a puls isti", shortSame: "kraće nego %s, ali opterećenje nije manje",
		onlyLonger: "opterećenje je veće nego %s po trajanju", onlySame: "po trajanju je opterećenje isto kao %s", onlyShorter: "opterećenje je manje nego %s: bilo je kraće",
	},
}

// sessionTakeaway is the conclusion of the note. load is its direction: 1 harder,
// -1 easier, 0 neither. Empty when there is nothing to compare with.
func sessionTakeaway(measures []Measure, lang string) (text string, load int) {
	side := map[string]*int{}
	against := ""
	w := sessionTakeaways[lang]
	for _, m := range measures {
		if m.compared {
			side[m.ID] = &m.side
			if m.ID == MeasureDuration {
				against = w.last
				if m.Stands != "" {
					against = w.usual
				}
			}
		}
	}
	long, pulse, energy := side[MeasureDuration], side[MeasurePulse], side[MeasureEnergy]
	if long == nil {
		return "", 0
	}
	quick := side[MeasureSpeed]
	if p := side[MeasurePace]; p != nil {
		faster := -*p
		quick = &faster
	}
	say := func(pattern string, direction int) (string, int) { return fmt.Sprintf(pattern, against), direction }
	if pulse == nil {
		switch {
		case *long > 0:
			return say(w.onlyLonger, 1)
		case *long < 0:
			return say(w.onlyShorter, -1)
		}
		return say(w.onlySame, 0)
	}
	if quick != nil && *long == 0 || quick != nil && *quick != 0 {
		switch {
		case *quick > 0 && *pulse > 0:
			return say(w.brisk, 1)
		case *quick > 0:
			return say(w.quickEasy, 0)
		case *quick < 0 && *pulse < 0:
			return say(w.slowCalm, -1)
		case *quick < 0 && *pulse > 0:
			return say(w.slowHard, 1)
		case *quick < 0:
			return say(w.slowSame, 0)
		case *pulse > 0:
			return say(w.paceHard, 1)
		case *pulse < 0:
			return say(w.paceEasy, -1)
		}
	}
	switch {
	case *pulse > 0 && *long > 0:
		return say(w.bothMore, 1)
	case *pulse > 0 && *long == 0:
		return say(w.harder, 1)
	case *pulse > 0:
		return say(w.shortHard, 0)
	case *pulse < 0 && *long > 0:
		return say(w.longCalm, 0)
	case *pulse < 0 && *long == 0:
		return say(w.calmer, -1)
	case *pulse < 0:
		return say(w.bothLess, -1)
	case *long > 0 && energy != nil && *energy <= 0:
		return say(w.longSame, 0)
	case *long > 0:
		return say(w.longer, 1)
	case *long < 0 && energy != nil && *energy >= 0:
		return say(w.shortSame, 0)
	case *long < 0:
		return say(w.shorter, -1)
	}
	return say(w.same, 0)
}
