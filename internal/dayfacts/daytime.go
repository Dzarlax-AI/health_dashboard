package dayfacts

import "slices"

// aboutSleep are the conclusions whose advice rests on the nights before.
var aboutSleep = map[string]bool{"easy": true, "bed": true, "catch_up": true, "recover_sleep": true}

// withoutToldNight leaves the last night out of the material of a daytime card,
// except for what explains the advice or little energy: never a long or good night.
func withoutToldNight(m Material) Material {
	if !m.Daytime {
		return m
	}
	var sleep, energy *Fact
	for i, f := range m.Facts {
		switch f.Metric {
		case "sleep":
			sleep = &m.Facts[i]
		case "energy":
			energy = &m.Facts[i]
		}
	}
	long := sleep != nil && sleep.Value >= sleep.Usual+nightApart/2
	short := sleep != nil && sleep.Value <= sleep.Usual-nightApart
	weak := energy != nil && energy.Notable && energy.Worse
	explains := aboutSleep[m.Decision.Kind] || short && weak
	m.Facts = slices.DeleteFunc(slices.Clone(m.Facts), func(f Fact) bool {
		switch f.Metric {
		case "sleep":
			return !explains || long
		case "recovery", "night_hr", "night_hrv":
			return !explains || !f.Worse
		}
		return false
	})
	// The day leads: what is left of the night only explains.
	slices.SortStableFunc(m.Facts, func(a, b Fact) int { return boolInt(ofNight(a)) - boolInt(ofNight(b)) })
	return m
}

func ofNight(f Fact) bool {
	return f.Metric == "sleep" || f.Metric == "recovery" || f.Metric == "night_hr" || f.Metric == "night_hrv"
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// withoutNightLines drops what a morning card tells of the night.
func withoutNightLines(lines []storyLine) []storyLine {
	return slices.DeleteFunc(lines, func(l storyLine) bool {
		return l.about == aboutNight || l.about == aboutAfter || l.about == aboutAdvice
	})
}

type dayWords struct {
	load   map[int]string // side of the usual: -1, 0, 1
	energy map[int]string
}

var dayLines = map[string]dayWords{
	"ru": {
		load: map[int]string{-1: "движения сегодня меньше, чем обычно", 0: "движения сегодня столько же, сколько обычно",
			1: "движения сегодня больше, чем обычно"},
		energy: map[int]string{-1: "сил сейчас меньше, чем обычно в это время", 0: "сил сейчас столько же, сколько обычно в это время",
			1: "сил сейчас больше, чем обычно в это время"},
	},
	"en": {
		load: map[int]string{-1: "less movement today than usual", 0: "as much movement today as usual",
			1: "more movement today than usual"},
		energy: map[int]string{-1: "less energy now than usual at this time", 0: "as much energy now as usual at this time",
			1: "more energy now than usual at this time"},
	},
	"sr": {
		load: map[int]string{-1: "danas je manje kretanja nego obično", 0: "danas je kretanja koliko i obično",
			1: "danas je više kretanja nego obično"},
		energy: map[int]string{-1: "energije je sada manje nego obično u ovo doba", 0: "energije je sada koliko i obično u ovo doba",
			1: "energije je sada više nego obično u ovo doba"},
	},
}

// ordinaryDay says how an uneventful day itself is going, once anything in it differs
// from the usual. Less movement counts only by the evening: before it the day goes on.
func (l *languageWords) ordinaryDay(m Material, lang string) []string {
	w := dayLines[lang]
	var out []string
	differs := false
	for _, metric := range []string{"load", "energy"} {
		i := slices.IndexFunc(m.Facts, func(f Fact) bool { return f.Metric == metric })
		if i < 0 {
			continue
		}
		side, lines := l.item(m.Facts[i], lang).Side, w.load
		if metric == "energy" {
			lines = w.energy
		} else if side < 0 && m.Hour < eveningHour {
			continue
		}
		out, differs = append(out, lines[side]), differs || side != 0
	}
	if !differs {
		return nil // the ready phrase says it better than a card of its own
	}
	return out
}
