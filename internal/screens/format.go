package screens

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// supportedLang maps any language to one the screen texts support (English
// is the fallback, like the explanation operation).
func supportedLang(lang string) string {
	switch lang {
	case "ru", "sr":
		return lang
	}
	return "en"
}

// formatDuration writes whole minutes as "6 h 58 min", "7 h" or "42 min".
func formatDuration(minutes int, lang string) string {
	h, m := "h", "min"
	if lang == "ru" {
		h, m = "ч", "мин"
	}
	switch {
	case minutes < 0:
		minutes = 0
		fallthrough
	case minutes < 60:
		return fmt.Sprintf("%d %s", minutes, m)
	case minutes%60 == 0:
		return fmt.Sprintf("%d %s", minutes/60, h)
	}
	return fmt.Sprintf("%d %s %d %s", minutes/60, h, minutes%60, m)
}

var ruMonths = [...]string{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}
var srMonths = [...]string{"januar", "februar", "mart", "april", "maj", "jun", "jul", "avgust", "septembar", "oktobar", "novembar", "decembar"}

// formatDayMonth writes a YYYY-MM-DD date as "December 11", "11 декабря" or
// "11. decembar". An unparsable date is returned unchanged.
func formatDayMonth(date, lang string) string {
	t, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return date
	}
	switch lang {
	case "ru":
		return fmt.Sprintf("%d %s", t.Day(), ruMonths[t.Month()-1])
	case "sr":
		return fmt.Sprintf("%d. %s", t.Day(), srMonths[t.Month()-1])
	}
	return t.Month().String() + fmt.Sprintf(" %d", t.Day())
}

// formatPercent writes a percentage rounded to a whole number: "91%".
func formatPercent(v float64) string { return strconv.Itoa(int(math.Round(v))) + "%" }

// formatNumber writes v with a fixed count of decimals and the decimal
// separator of the language: a comma for ru and sr, a point for en.
func formatNumber(v float64, decimals int, lang string) string {
	if decimals < 0 {
		decimals = 0
	}
	s := strconv.FormatFloat(v, 'f', decimals, 64)
	if lang == "ru" || lang == "sr" {
		s = strings.Replace(s, ".", ",", 1)
	}
	return s
}

// formatSigned writes a delta with an explicit sign: "+1.2", "−0,4" (true
// minus sign), and "0" for a value that rounds to zero.
func formatSigned(v float64, decimals int, lang string) string {
	body := formatNumber(math.Abs(v), decimals, lang)
	if strings.Trim(body, "0.,") == "" {
		return body
	}
	if v < 0 {
		return "−" + body
	}
	return "+" + body
}

// formatTimeOfDay writes a clock time as 24-hour HH:MM in every language.
func formatTimeOfDay(t time.Time, _ string) string { return t.Format("15:04") }

// formatMinutesOfDay writes minutes since midnight as HH:MM, wrapping around midnight.
func formatMinutesOfDay(minutes int, _ string) string {
	minutes = ((minutes % 1440) + 1440) % 1440
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}

var unitLabels = map[string][3]string{ // en, ru, sr
	"bpm":     {"bpm", "уд/мин", "otk/min"},
	"ms":      {"ms", "мс", "ms"},
	"kcal":    {"kcal", "ккал", "kcal"},
	"steps":   {"steps", "шагов", "koraka"},
	"km":      {"km", "км", "km"},
	"celsius": {"°C", "°C", "°C"},
}

var unitDecimals = map[string]int{"bpm": 0, "ms": 0, "kcal": 0, "steps": 0, "km": 1, "celsius": 1}

// shortThousands is a count from 10 000 up in whole thousands, "" below that.
// It rounds down: a widget must not show steps that were not walked yet.
func shortThousands(v float64, lang string) string {
	if v < 10000 {
		return ""
	}
	suffix := "k"
	if lang == "ru" {
		suffix = "к"
	}
	return formatNumber(math.Floor(v/1000), 0, lang) + suffix
}

// groupThousands inserts the thousands separator of the language into the
// integer part: "8,432" (en), "8 432" with a no-break space (ru), "8.432" (sr).
func groupThousands(s, lang string) string {
	sep := ","
	switch lang {
	case "ru":
		sep = " "
	case "sr":
		sep = "."
	}
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	intPart, frac := s, ""
	if i := strings.IndexAny(s, ".,"); i >= 0 {
		intPart, frac = s[:i], s[i:]
	}
	if len(intPart) <= 3 {
		return sign + s
	}
	var b strings.Builder
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteString(sep)
		}
		b.WriteRune(r)
	}
	return sign + b.String() + frac
}

// formatValueUnit writes a value with its unit: "58 bpm", "42 мс",
// "8 432 шагов", "5,2 km", "36,6 °C". Units are bpm, ms, kcal, steps, km and
// celsius; for any other unit the bare number is written. Steps and kcal
// carry the thousands separator from 1 000 up.
func formatValueUnit(v float64, unit, lang string) string {
	decimals, known := unitDecimals[unit]
	if !known && v != math.Trunc(v) {
		decimals = 1
	}
	number := formatNumber(v, decimals, lang)
	if unit == "steps" || unit == "kcal" {
		number = groupThousands(number, lang)
	}
	labels, ok := unitLabels[unit]
	if !ok {
		return number
	}
	label := labels[0]
	switch lang {
	case "ru":
		label = labels[1]
	case "sr":
		label = labels[2]
	}
	return number + " " + label
}

// ObservationDate includes the year even when a rare reading predates January.
func ObservationDate(date, lang string) string {
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return date
	}
	return formatDayMonth(date, lang) + " " + date[:4]
}
