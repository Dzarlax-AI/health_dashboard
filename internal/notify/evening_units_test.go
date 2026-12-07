package notify

import (
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/insight"
	"health-receiver/internal/storage"
)

// The evening "today so far" block uses localized units and never compares
// an unfinished day with a complete yesterday.
func TestEveningTodayCardsUseLocalizedUnitsWithoutYesterdayTrend(t *testing.T) {
	loc := time.UTC
	today := time.Now().In(loc).Format("2006-01-02")
	dash := &storage.DashboardResponse{Date: today, Cards: []storage.CardData{
		{Metric: "step_count", Value: 4321.6, Prev: 11000, Unit: "count"},
		{Metric: "active_energy", Value: 250.4, Prev: 600, Unit: "kcal"},
		{Metric: "apple_exercise_time", Value: 12, Prev: 45, Unit: "min"},
	}}
	for lang, want := range map[string][]string{
		"en": {"4322 steps", "250 kcal", "12 min"},
		"ru": {"4322 шаг", "250 ккал", "12 мин"},
	} {
		got := formatEvening(&health.BriefingResponse{Date: today}, dash, lang, loc, freshness{})
		for _, fragment := range want {
			if !strings.Contains(got, fragment) {
				t.Errorf("%s evening misses %q:\n%s", lang, fragment, got)
			}
		}
		for _, banned := range []string{"count", "%"} {
			if strings.Contains(got, banned) {
				t.Errorf("%s evening contains %q:\n%s", lang, banned, got)
			}
		}
	}
}

// Only a recognized matching unit is localized. kJ must never be relabelled
// as kcal, and a deliberately blank unit (mixed or unknown sources) stays
// blank instead of gaining a guessed label.
func TestEveningTodayCardsKeepUnrecognizedAndBlankUnits(t *testing.T) {
	loc := time.UTC
	today := time.Now().In(loc).Format("2006-01-02")
	dash := &storage.DashboardResponse{Date: today, Cards: []storage.CardData{
		{Metric: "step_count", Value: 4321, Unit: ""},
		{Metric: "active_energy", Value: 1046, Unit: "kJ"},
		{Metric: "apple_exercise_time", Value: 12, Unit: ""},
	}}
	for _, lang := range []string{"en", "ru", "sr"} {
		got := formatEvening(&health.BriefingResponse{Date: today}, dash, lang, loc, freshness{})
		if !strings.Contains(got, "1046 kJ") {
			t.Errorf("%s evening lost the kJ unit:\n%s", lang, got)
		}
		for _, guessed := range []string{"kcal", "ккал", "steps", "шаг", "koraka", "4321 ", "12 "} {
			if strings.Contains(got, guessed) {
				t.Errorf("%s evening guessed a unit %q:\n%s", lang, guessed, got)
			}
		}
		if !strings.Contains(got, "4321\n") || !strings.Contains(got, "12\n") {
			t.Errorf("%s evening should show blank-unit values without a label:\n%s", lang, got)
		}
	}
	for _, tc := range []struct{ metric, unit, want string }{
		{"active_energy", "kcal", "kcal"},
		{"active_energy", " KCAL ", "kcal"},
		{"active_energy", "kJ", "kJ"},
		{"active_energy", "", ""},
		{"step_count", "count", "steps"},
		{"apple_exercise_time", "min", "min"},
		{"apple_exercise_time", "h", "h"},
	} {
		if got := eveningCardUnit(tc.metric, tc.unit, "en"); got != tc.want {
			t.Errorf("eveningCardUnit(%q, %q) = %q, want %q", tc.metric, tc.unit, got, tc.want)
		}
	}
}

// A card the dashboard carried from an earlier day names that day, so the
// "today" block never presents an older value as today's.
func TestEveningTodayCardsDateCarriedValues(t *testing.T) {
	loc := time.UTC
	now := time.Now().In(loc)
	today := now.Format("2006-01-02")
	earlier := now.AddDate(0, 0, -3).Format("2006-01-02")
	dash := &storage.DashboardResponse{Date: today, Cards: []storage.CardData{
		{Metric: "step_count", Value: 4000, Unit: "count", Date: today},
		{Metric: "active_energy", Value: 400, Unit: "kcal", Date: earlier},
	}}
	got := formatEvening(&health.BriefingResponse{Date: today}, dash, "en", loc, freshness{})
	if want := "400 kcal · " + insight.ShortDate("en", earlier); !strings.Contains(got, want) {
		t.Errorf("carried card misses its date %q:\n%s", want, got)
	}
	if strings.Contains(got, "4000 steps ·") {
		t.Errorf("today's card must not carry a date:\n%s", got)
	}
}
