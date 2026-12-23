package dayfacts

import "slices"

// takeaways are the conclusions that the server can answer for. The writer only
// rewords them: it is told to make none of its own.
var takeaways = map[string]struct {
	stressPassed, stressStays, rested, unrested, shortAndWeak, spent, calmerNights, restlessNights string
}{
	"ru": {"напряжённой была только часть дня, дальше стало спокойно", "пульс в покое пока не вернулся к обычному",
		"похоже, эта ночь дала хорошо отдохнуть", "похоже, эта ночь дала мало отдыха", "сна было мало, и сил сегодня тоже мало", "похоже, силы сегодня ушли на движение",
		"ночи в целом стали спокойнее", "ночи в целом стали менее спокойными"},
	"en": {"only a part of the day was tense, it was calm afterwards", "the pulse at rest is not back to the usual yet",
		"it seems this night gave a good rest", "it seems this night gave little rest", "there was little sleep, and there is little energy today too", "it seems today's energy went into moving",
		"the nights have become calmer on the whole", "the nights have become less calm on the whole"},
	"sr": {"napet je bio samo deo dana, posle je bilo mirno", "puls u miru se još nije vratio na uobičajeni",
		"izgleda da je ova noć donela dobar odmor", "izgleda da je ova noć donela malo odmora", "sna je bilo malo, a i energije je danas malo", "izgleda da je današnja energija otišla na kretanje",
		"noći su u celini postale mirnije", "noći su u celini postale manje mirne"},
}

// takeaway says what the told facts come to. One measure of the night alone proves
// nothing, so a night is judged only by its length and its pulse together.
func (l *languageWords) takeaway(m Material, story []string, lang string) string {
	w := takeaways[lang]
	if m.Stress != nil {
		if m.Stress.Settled {
			return w.stressPassed
		}
		return w.stressStays
	}
	facts, side := map[string]Fact{}, map[string]int{}
	for _, f := range m.Facts {
		item := l.item(f, lang)
		facts[f.Metric], side[f.Metric] = f, item.Side
		if f.Notable { // rare for this person, however small the difference looks
			side[f.Metric] = item.Off
		}
	}
	// A night is long and short by the same measure as in the story.
	night, known := facts["sleep"]
	known = known && !m.NightPartial
	long, short := known && night.Value >= night.Usual+nightApart/2, known && night.Value <= night.Usual-nightApart
	weak := facts["energy"].Notable && side["energy"] < 0
	switch {
	case long && side["night_hr"] < 0:
		return w.rested
	case short && side["night_hr"] > 0:
		return w.unrested
	case short && weak:
		return w.shortAndWeak
	case weak && (side["steps"] > 0 || side["load"] > 0):
		return w.spent
	}
	pulse := weekLines[lang]["night_hr"]
	switch {
	case slices.Contains(story, pulse[1]):
		return w.calmerNights
	case slices.Contains(story, pulse[0]):
		return w.restlessNights
	}
	return ""
}
