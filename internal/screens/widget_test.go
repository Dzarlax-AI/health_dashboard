package screens

import (
	"testing"

	api "health-receiver/internal/api"
	"health-receiver/internal/health"
)

func widgetInput(day string) TodayInput {
	return TodayInput{Catalog: 5, Lang: "ru", GeneratedAt: now, Briefing: health.BriefingResponse{
		Date: day, Today: day,
		EnergyBank:              &health.EnergyBank{Current: 64, ExplanationKey: "energy"},
		RecoveryPct:             78,
		SleepDurationComparison: &health.SleepDurationComparison{WakeDate: "2026-12-10", DurationMinutes: i(440), ExplanationKey: "sleep_duration"},
	}, Insights: api.TodayInsightsResponse{
		DailyInsightSnapshot: &health.DailyInsightSnapshot{Date: day},
		Verdict:              &health.InsightVerdict{Title: "Умеренная нагрузка", Reason: "Сон почти как обычно."},
	}}
}

func TestWidgetComposedGolden(t *testing.T) {
	view := BuildWidget(widgetInput("2026-12-11"))
	if err := view.ValidateCatalog(5); err != nil {
		t.Fatal(err)
	}
	items := view.Hero.RingRow.Items
	if items[0].ValueText != "78" || items[0].Caption != "" || items[1].ValueText != "64" || items[1].Title != "Энергия" {
		t.Fatalf("values of today %+v", items)
	}
	// Last night's sleep is not in yet: the newest one keeps its date.
	if items[2].ValueText != "7 ч 20 мин" || items[2].Caption != "10 декабря" {
		t.Fatalf("sleep of another day %+v", items[2])
	}
	assertScreenGolden(t, view, "v5_widget_composed.json")
}

func TestWidgetNeverShowsZeroForMissingValues(t *testing.T) {
	const day = "2026-12-11"
	for _, lang := range []string{"en", "ru", "sr"} {
		view := BuildWidget(TodayInput{Catalog: 5, Lang: lang, GeneratedAt: now, Briefing: health.BriefingResponse{Date: day, Today: day}})
		if err := view.ValidateCatalog(5); err != nil {
			t.Fatal(err)
		}
		if len(view.Blocks) != 0 {
			t.Fatalf("no verdict must leave no block: %+v", view.Blocks)
		}
		for _, item := range view.Hero.RingRow.Items {
			if item.ValueText != "—" || item.Fraction != nil || item.AsOf != "" || item.Caption != "" {
				t.Errorf("%s: missing value shown as %+v", lang, item)
			}
		}
	}
}

func TestWidgetKeepsTheDateOfAnOlderRecovery(t *testing.T) {
	in := widgetInput("2026-12-11")
	in.Briefing.RecoveryPct = 0
	in.Briefing.ReadinessLatest = &health.DatedValue{Value: 71, Date: "2026-12-09"}
	r := BuildWidget(in).Hero.RingRow.Items[0]
	if r.ValueText != "71" || r.AsOf != "2026-12-09" || r.Caption != "9 декабря" {
		t.Fatalf("older recovery %+v", r)
	}
}
