package notify

import (
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

func TestMorningReportPrintsLatestEnergyAndRecoveryWithDate(t *testing.T) {
	b := &health.BriefingResponse{
		Date:            "2026-12-07",
		ReadinessLatest: &health.DatedValue{Value: 72, Date: "2026-12-06"},
		EnergyLatest:    &health.DatedValue{Value: 41, Date: "2026-12-06"},
	}
	got := formatMorning(b, nil, "ru", time.UTC, freshness{}, false)
	for _, want := range []string{"72 из 100 · 6 дек", "41 из 100 · 6 дек"} {
		if !strings.Contains(got, want) {
			t.Errorf("morning report misses %q:\n%s", want, got)
		}
	}
	for _, banned := range []string{"Актуальных данных о восстановлении пока нет", "Актуальной оценки энергии пока нет", "Среднее за 7 дней"} {
		if strings.Contains(got, banned) {
			t.Errorf("morning report still says %q:\n%s", banned, got)
		}
	}
}

func TestMorningReportOmitsDateForTodayValue(t *testing.T) {
	b := &health.BriefingResponse{
		Date:         "2026-12-07",
		EnergyLatest: &health.DatedValue{Value: 41, Date: "2026-12-07"},
	}
	got := formatMorning(b, nil, "en", time.UTC, freshness{}, false)
	if !strings.Contains(got, "41 of 100") || strings.Contains(got, "41 of 100 ·") {
		t.Errorf("today's energy must carry no date:\n%s", got)
	}
}

func TestMorningRecoveryDetailsCarryTheirOwnDate(t *testing.T) {
	b := &health.BriefingResponse{
		Date: "2026-12-07",
		Sections: []health.BriefingSection{{Key: "recovery", Title: "Recovery", Summary: "ok", Details: []health.BriefingDetail{
			{Label: "HRV", Value: "48 ms", AsOf: "2026-12-05"},
			{Label: "Resting HR", Value: "55 bpm", AsOf: "2026-12-07"},
		}}},
	}
	got := formatMorning(b, nil, "en", time.UTC, freshness{}, false)
	if !strings.Contains(got, "HRV: 48 ms · Dec 5") || !strings.Contains(got, "Resting HR: 55 bpm\n") {
		t.Errorf("recovery facts lost their dates:\n%s", got)
	}
	if strings.Contains(got, "7-day average") {
		t.Errorf("period average leaked into the report:\n%s", got)
	}
}

func TestEveningReportDatesStaleEnergyReadinessAndActivity(t *testing.T) {
	loc := time.UTC
	today := time.Now().In(loc).Format("2006-01-02")
	old := time.Now().In(loc).AddDate(0, 0, -1).Format("2006-01-02")
	b := &health.BriefingResponse{
		Date:            old,
		ReadinessScore:  70,
		ReadinessLatest: &health.DatedValue{Value: 70, Date: old},
		EnergyLatest:    &health.DatedValue{Value: 33, Date: old},
	}
	dash := &storage.DashboardResponse{Date: old, Cards: []storage.CardData{
		{Metric: "step_count", Value: 8000, Unit: "count"},
		{Metric: "apple_exercise_time", Value: 25, Unit: "min"},
	}}
	got := formatEvening(b, dash, "en", loc, freshness{})
	short := shortOf(t, old)
	for _, want := range []string{"33 of 100 · " + short, "70 of 100 · " + short, "Latest activity · " + short, "8000 steps", "25 min"} {
		if !strings.Contains(got, want) {
			t.Errorf("evening report misses %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "No activity data") {
		t.Errorf("bare no-activity banner despite an older day:\n%s", got)
	}

	b.ReadinessLatest.Date, b.EnergyLatest.Date = today, today
	if got := formatEvening(b, &storage.DashboardResponse{}, "en", loc, freshness{}); strings.Contains(got, " · ") && strings.Contains(got, "of 100 ·") {
		t.Errorf("today's values must carry no date:\n%s", got)
	}
}

func shortOf(t *testing.T, day string) string {
	t.Helper()
	d, err := time.Parse("2006-01-02", day)
	if err != nil {
		t.Fatal(err)
	}
	return d.Format("Jan ") + strings.TrimPrefix(d.Format("2"), "0")
}

func TestEveningReadinessFallbackShowsTheDatedDaysOwnScore(t *testing.T) {
	loc := time.UTC
	today := time.Now().In(loc).Format("2006-01-02")
	old := time.Now().In(loc).AddDate(0, 0, -2).Format("2006-01-02")
	// Today has no served score (0); the newest scored day is two days back.
	b := &health.BriefingResponse{
		Date:            today,
		ReadinessScore:  0,
		ReadinessLatest: &health.DatedValue{Value: 82, Date: old},
	}
	got := formatEvening(b, &storage.DashboardResponse{}, "en", loc, freshness{})
	if !strings.Contains(got, "82 of 100 · "+shortOf(t, old)) {
		t.Fatalf("fallback must print the dated day's own score:\n%s", got)
	}
	if strings.Contains(got, "0 of 100") && !strings.Contains(got, "82 of 100") {
		t.Fatalf("today's zero under an old date:\n%s", got)
	}
}

func TestHeldEnergyRetainsDayWithoutLatest(t *testing.T) {
	for _, action := range []string{"moderate", health.InsufficientData} {
		b := &health.BriefingResponse{Date: "2026-12-07", EnergyBank: &health.EnergyBank{Current: 44, Capacity: 80, ValueDate: "2026-12-05", ActionVerdict: action}}
		var out strings.Builder
		renderEnergyBank(&out, b, "ru", b.Date)
		if !strings.Contains(out.String(), "44 из 100 · 5 дек") {
			t.Fatalf("held energy date lost: %s", out.String())
		}
	}
}

func TestEnergyReportHonorsFinalCap(t *testing.T) {
	bank := &health.EnergyBank{Current: 84, Capacity: 90, ActionVerdict: "push_hard", VerdictReason: "uncapped"}
	b := &health.BriefingResponse{EnergyBank: bank, TodayGuidance: &health.DashboardTodayGuidance{Action: "moderate", Label: "Moderate", Reason: "Partial sleep"}}
	var out strings.Builder
	renderEnergyBank(&out, b, "en", "2026-12-07")
	if !strings.Contains(out.String(), "Partial sleep") || strings.Contains(out.String(), "uncapped") || bank.ActionVerdict != "push_hard" {
		t.Fatal(out.String())
	}
	bank.ActionVerdict = health.InsufficientData
	if b.DisplayEnergyBank().ActionVerdict != health.InsufficientData {
		t.Fatal("revived expired advice")
	}
}
