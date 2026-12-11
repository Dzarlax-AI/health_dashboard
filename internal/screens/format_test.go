package screens

import (
	"testing"
	"time"
)

func TestFormatPercent(t *testing.T) {
	for in, want := range map[float64]string{0: "0%", 90.6: "91%", 91.4: "91%", 100: "100%"} {
		if got := formatPercent(in); got != want {
			t.Errorf("formatPercent(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatNumber(t *testing.T) {
	cases := []struct {
		v        float64
		decimals int
		lang     string
		want     string
	}{
		{36.6, 1, "en", "36.6"}, {36.6, 1, "ru", "36,6"}, {36.6, 1, "sr", "36,6"},
		{7, 0, "ru", "7"}, {7, 2, "sr", "7,00"}, {7.256, 2, "en", "7.26"}, {-0.5, 1, "ru", "-0,5"},
		{1.5, -1, "en", "2"},
	}
	for _, c := range cases {
		if got := formatNumber(c.v, c.decimals, c.lang); got != c.want {
			t.Errorf("formatNumber(%v, %d, %s) = %q, want %q", c.v, c.decimals, c.lang, got, c.want)
		}
	}
}

func TestFormatSigned(t *testing.T) {
	cases := []struct {
		v    float64
		lang string
		want string
	}{
		{1.2, "en", "+1.2"}, {1.2, "ru", "+1,2"}, {1.2, "sr", "+1,2"},
		{-0.4, "en", "−0.4"}, {-0.4, "ru", "−0,4"}, {-0.4, "sr", "−0,4"},
		{0, "en", "0.0"}, {-0.04, "ru", "0,0"}, {0.04, "sr", "0,0"},
	}
	for _, c := range cases {
		if got := formatSigned(c.v, 1, c.lang); got != c.want {
			t.Errorf("formatSigned(%v, %s) = %q, want %q", c.v, c.lang, got, c.want)
		}
	}
	if got := formatSigned(12, 0, "en"); got != "+12" {
		t.Errorf("whole delta = %q", got)
	}
}

func TestFormatTimeOfDay(t *testing.T) {
	at := time.Date(2026, 12, 11, 6, 5, 0, 0, time.UTC)
	for _, lang := range []string{"en", "ru", "sr"} {
		if got := formatTimeOfDay(at, lang); got != "06:05" {
			t.Errorf("%s: %q", lang, got)
		}
	}
	for in, want := range map[int]string{0: "00:00", 425: "07:05", 1439: "23:59", 1440: "00:00", -30: "23:30"} {
		if got := formatMinutesOfDay(in, "ru"); got != want {
			t.Errorf("formatMinutesOfDay(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatValueUnit(t *testing.T) {
	cases := []struct {
		v    float64
		unit string
		lang string
		want string
	}{
		{58, "bpm", "en", "58 bpm"}, {58, "bpm", "ru", "58 уд/мин"}, {58, "bpm", "sr", "58 otk/min"},
		{42.4, "ms", "en", "42 ms"}, {42.4, "ms", "ru", "42 мс"}, {42.6, "ms", "sr", "43 ms"},
		{520, "kcal", "en", "520 kcal"}, {1520, "kcal", "ru", "1 520 ккал"}, {1520, "kcal", "sr", "1.520 kcal"},
		{8432, "steps", "en", "8,432 steps"}, {8432, "steps", "ru", "8 432 шагов"}, {8432, "steps", "sr", "8.432 koraka"},
		{432, "steps", "en", "432 steps"}, {1234567, "steps", "en", "1,234,567 steps"},
		{5.24, "km", "en", "5.2 km"}, {5.24, "km", "ru", "5,2 км"}, {5.26, "km", "sr", "5,3 km"},
		{36.6, "celsius", "en", "36.6 °C"}, {36.6, "celsius", "ru", "36,6 °C"}, {36.6, "celsius", "sr", "36,6 °C"},
		{7, "count", "en", "7"}, {7.5, "number", "ru", "7,5"},
	}
	for _, c := range cases {
		if got := formatValueUnit(c.v, c.unit, c.lang); got != c.want {
			t.Errorf("formatValueUnit(%v, %s, %s) = %q, want %q", c.v, c.unit, c.lang, got, c.want)
		}
	}
}
