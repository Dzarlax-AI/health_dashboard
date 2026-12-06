package health

import (
	"fmt"
	"math"
)

// readableSleepDuration supplies the exact minute-based wording to the model;
// it must not reconstruct hours and minutes from a rounded decimal hour.
func readableSleepDuration(hours float64, locale string) string {
	if math.IsNaN(hours) || math.IsInf(hours, 0) || hours < 0 {
		return "—"
	}
	return readableSleepMinutes(int(math.Round(hours*60)), locale)
}

func readableSleepMinutes(minutes int, locale string) string {
	hourUnit, minuteUnit := "h", "min"
	if normalizeDailyInsightLocale(locale) == "ru" {
		hourUnit, minuteUnit = "ч", "мин"
	}
	hours, rest := minutes/60, minutes%60
	if hours == 0 {
		return fmt.Sprintf("%d %s", rest, minuteUnit)
	}
	if rest == 0 {
		return fmt.Sprintf("%d %s", hours, hourUnit)
	}
	return fmt.Sprintf("%d %s %d %s", hours, hourUnit, rest, minuteUnit)
}

// FormatHoursLS renders a duration in hours as "8 h 10 min" using the
// localized fmt_duration_* templates of ls. User-facing text never shows
// decimal hours.
func FormatHoursLS(hours float64, ls LangStrings) string {
	if math.IsNaN(hours) || math.IsInf(hours, 0) || hours < 0 {
		return "—"
	}
	minutes := int(math.Round(hours * 60))
	h, m := minutes/60, minutes%60
	hm, onlyH, onlyM := ls["fmt_duration_hm"], ls["fmt_duration_h"], ls["fmt_duration_m"]
	if hm == "" || onlyH == "" || onlyM == "" {
		return readableSleepMinutes(minutes, "en")
	}
	switch {
	case h == 0:
		return fmt.Sprintf(onlyM, m)
	case m == 0:
		return fmt.Sprintf(onlyH, h)
	default:
		return fmt.Sprintf(hm, h, m)
	}
}
