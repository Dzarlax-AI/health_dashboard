package dayfacts

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Unit families of a written number; "" is a number with no unit of its own.
const (
	UnitDuration = "duration" // Value is in minutes
	UnitPercent  = "%"
	UnitBPM      = "bpm"
	UnitMS       = "ms"
	UnitDays     = "days"
	UnitKM       = "km"
	UnitSteps    = "steps"
	UnitClock    = "clock"
	UnitKCal     = "kcal"
	UnitSpeed    = "km/h"
)

// Number is a number as written, normalised.
type Number struct{ Value, Unit string }

// NumberSet holds the numbers a text may repeat.
type NumberSet map[Number]bool

// Has reports whether n may be written. A number without a unit repeats any
// number but a duration or a clock time; with a unit the unit must be the same.
func (s NumberSet) Has(n Number) bool {
	if s[n] {
		return true
	}
	if n.Unit != "" {
		return false
	}
	for have := range s {
		if have.Value == n.Value && have.Unit != UnitDuration && have.Unit != UnitClock {
			return true
		}
	}
	return false
}

const thousandsSpaces = " \u00a0\u2009\u202f"

var (
	numberToken = regexp.MustCompile(`(\d{1,2}:\d{2})|\d+(?:\.\d+)?`)
	unitWord    = regexp.MustCompile(`^(?:[ \x{00a0}\x{2009}\x{202f}]*|-)(%|[\p{L}]+(?:/[\p{L}]+)?)`)
	minutesPart = regexp.MustCompile(`^[ \x{00a0}\x{2009}\x{202f}]*(?:(?:и|and|i)\s+)?(\d+)[ \x{00a0}\x{2009}\x{202f}]*(?:мин\p{L}*|min\p{L}*|m(?:[^\p{L}]|$))`)
	thousands   = map[string]*regexp.Regexp{
		"ru": thousandsPattern(""), "en": thousandsPattern(","), "sr": thousandsPattern("."),
	}
	decimalComma = regexp.MustCompile(`(\d),(\d)`)
)

func thousandsPattern(mark string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^\d:.,])(\d{1,3})[` + thousandsSpaces + mark + `](\d{3})($|[^\d])`)
}

// NumberAt is a number and where it stands in the normalised text.
type NumberAt struct {
	Number
	Start, End int
}

// Numbers reads the numbers of a text in one language: durations become one
// value in minutes, thousands separators go and the decimal comma is a point.
func Numbers(text, lang string) []Number {
	_, found := NumbersAt(text, lang)
	var out []Number
	for _, n := range found {
		out = append(out, n.Number)
	}
	return out
}

// NumbersAt is Numbers with the places, and the text they refer to.
func NumbersAt(text, lang string) (string, []NumberAt) {
	if re := thousands[lang]; re != nil {
		for range 3 {
			text = re.ReplaceAllString(text, "$1$2$3$4")
		}
	}
	if lang != "en" {
		text = decimalComma.ReplaceAllString(text, "$1.$2")
	}
	var out []NumberAt
	end := 0
	for _, at := range numberToken.FindAllStringSubmatchIndex(text, -1) {
		if at[0] < end {
			continue // the minutes of a duration already read
		}
		if r, _ := utf8.DecodeLastRuneInString(text[:at[0]]); unicode.IsLetter(r) {
			continue // a name such as VO2
		}
		token := text[at[0]:at[1]]
		if at[2] >= 0 {
			out = append(out, NumberAt{Number{token, UnitClock}, at[0], at[1]})
			continue
		}
		v, err := strconv.ParseFloat(token, 64)
		if err != nil {
			continue
		}
		rest := text[at[1]:]
		unit, length := "", 0
		if m := unitWord.FindStringSubmatchIndex(rest); m != nil {
			if word := strings.ToLower(rest[m[2]:m[3]]); lang != "en" || word != "sat" { // "a pulse of 54 sat below"
				unit, length = unitOf(word), m[1]
			}
		}
		switch unit {
		case "hour":
			v *= 60
			if m := minutesPart.FindStringSubmatchIndex(rest[length:]); m != nil {
				minutes, _ := strconv.Atoi(rest[length+m[2] : length+m[3]])
				v += float64(minutes)
				end = at[1] + length + m[1]
			}
			unit = UnitDuration
		case "minute":
			unit = UnitDuration
		}
		out = append(out, NumberAt{Number{strconv.FormatFloat(v, 'f', -1, 64), unit}, at[0], max(at[1], end)})
	}
	return text, out
}

func unitOf(word string) string {
	is := func(exact ...string) bool {
		for _, e := range exact {
			if word == e {
				return true
			}
		}
		return false
	}
	starts := func(prefixes ...string) bool {
		for _, p := range prefixes {
			if strings.HasPrefix(word, p) {
				return true
			}
		}
		return false
	}
	switch {
	case word == "%" || starts("процент", "percent", "procen", "posto"):
		return UnitPercent
	case is("уд", "уд/мин", "bpm", "otk", "otk/min") || starts("удар", "beat", "otkucaj", "udar"):
		return UnitBPM
	case is("мс", "ms") || starts("миллисек", "милисек", "millisec", "milisek"):
		return UnitMS
	case is("ккал", "kcal", "cal") || starts("килокалор", "калор", "calor", "kilocal", "kalor", "kilokal"):
		return UnitKCal
	case is("км/ч", "km/h", "km/č"):
		return UnitSpeed
	case is("км", "km") || starts("километр", "kilomet"):
		return UnitKM
	case starts("шаг", "step", "korak", "korac"):
		return UnitSteps
	case is("день", "дня", "дней", "дн", "суток", "сутки", "day", "days", "dan", "dana") || starts("дневн"):
		return UnitDays
	case is("ч", "h", "hr", "hrs", "hour", "hours", "sat", "sata", "sati", "satu", "satima", "час", "часа", "часов", "часу", "часам", "часах", "часами"):
		return "hour"
	case starts("мин", "min"):
		return "minute"
	}
	return ""
}
