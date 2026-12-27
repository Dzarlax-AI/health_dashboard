package dayfacts

import "slices"

// takeaways are the conclusions that the server can answer for. The writer only
// rewords them: it is told to make none of its own.
var takeaways = map[string]struct {
	stressPassed, stressStays, rested, unrested, shortAndWeak, spent, calmerNights, restlessNights string
}{
	"ru": {"похоже, напряжение прошло", "пульс в покое пока не вернулся к обычному",
		"похоже, эта ночь дала хорошо отдохнуть", "похоже, эта ночь дала мало отдыха", "сна было мало, и сил сегодня тоже мало", "похоже, силы сегодня ушли на движение",
		"ночи в целом стали спокойнее", "ночи в целом стали менее спокойными"},
	"en": {"it seems the tension has passed", "the pulse at rest is not back to the usual yet",
		"it seems this night gave a good rest", "it seems this night gave little rest", "there was little sleep, and there is little energy today too", "it seems today's energy went into moving",
		"the nights have become calmer on the whole", "the nights have become less calm on the whole"},
	"sr": {"izgleda da je napetost prošla", "puls u miru se još nije vratio na uobičajeni",
		"izgleda da je ova noć donela dobar odmor", "izgleda da je ova noć donela malo odmora", "sna je bilo malo, a i energije je danas malo", "izgleda da je današnja energija otišla na kretanje",
		"noći su u celini postale mirnije", "noći su u celini postale manje mirne"},
}

// eveningHour is the hour from which a clear difference of the day's totals counts.
const eveningHour = 18

// takeaway says what the told facts come to. One measure of the night alone proves
// nothing, so a night is judged only by its length and its pulse together.
func (l *languageWords) takeaway(m Material, story []string, lang string) string {
	w := takeaways[lang]
	if m.Stress != nil {
		switch {
		case m.Stress.Settled:
			return w.stressPassed
		case m.Stress.Still:
			return w.stressStays
		}
		return ""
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
	// The night must not be judged against the decision, another sign or the person.
	felt := ""
	for _, a := range m.Answers {
		if a.DaysAgo == 0 {
			felt = a.Answer
		}
	}
	bad := func(metric string) bool { return facts[metric].Notable && facts[metric].Worse }
	poor := bad("recovery") || bad("night_hrv") || slices.Contains(m.Decision.Reasons, "recovery_low") || felt == "meh" || felt == "sick"
	good := slices.Contains(m.Decision.Reasons, "recovery_high") || felt == "great"
	// Rarely much, or clearly more by the evening, when the totals hardly move.
	more := func(metric string) bool {
		f := facts[metric]
		return side[metric] > 0 && (f.Notable || m.Hour >= eveningHour && f.Importance > 0 && f.Value >= 1.25*f.Usual)
	}
	switch {
	case !m.Daytime && long && side["night_hr"] < 0 && !poor:
		return w.rested
	case !m.Daytime && short && side["night_hr"] > 0 && !good:
		return w.unrested
	case short && weak:
		return w.shortAndWeak
	case weak && (more("steps") || more("load")):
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
