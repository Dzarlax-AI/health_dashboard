package screens

import (
	"fmt"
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
