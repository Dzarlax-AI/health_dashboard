package notify

import (
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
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
