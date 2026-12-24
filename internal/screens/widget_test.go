package screens

import (
	"reflect"
	"slices"
	"testing"

	api "health-receiver/internal/api"
	"health-receiver/internal/health"
)

func widgetInput(day string) TodayInput {
	return TodayInput{Catalog: 5, Lang: "ru", GeneratedAt: now, Briefing: health.BriefingResponse{
		Date: day, Today: day,
		EnergyBank:              &health.EnergyBank{Current: 64, ExplanationKey: "energy"},
		RecoveryPct:             78,
		LoadLatest:              &health.DatedValue{Value: 110, Date: day},
		SleepDurationComparison: &health.SleepDurationComparison{WakeDate: "2026-12-10", DurationMinutes: i(440), ExplanationKey: "sleep_duration"},
	}, Insights: api.TodayInsightsResponse{
		DailyInsightSnapshot: &health.DailyInsightSnapshot{Date: day},
		Verdict:              &health.InsightVerdict{Title: "Умеренная нагрузка", Reason: "Сон почти как обычно."},
		Monitor: []health.InsightMonitorTile{
			{Key: "respiratory_rate", Label: "Дыхание", ValueText: "14,2 вд/мин", State: "usual", StateLabel: "как обычно", AsOf: day},
			{Key: "spo2", Label: "SpO₂", Value: f(97), ValueText: "97 %", Unit: "%", State: "usual", StateLabel: "как обычно", Note: "за ночь", AsOf: day},
			{Key: "resting_hr", Label: "Пульс во сне", Value: f(61), ValueText: "61 уд/мин", Unit: "уд/мин", UsualLow: f(50), UsualHigh: f(56), RangeText: "Обычно 50–56 уд/мин", State: "above", StateLabel: "выше обычного", Adverse: true, AsOf: day},
			{Key: "hrv", Label: "ВСР во сне", Value: f(48), ValueText: "48 мс", Unit: "мс", State: "insufficient", StateLabel: "данные за 10 декабря", AsOf: "2026-12-10"},
		},
	}}
}

func TestWidgetComposedGolden(t *testing.T) {
	view := BuildWidget(widgetInput("2026-12-11"), WidgetActivity{Steps: &health.DatedValue{Value: 8412, Date: "2026-12-11"}, ExerciseMinutes: &health.DatedValue{Value: 42, Date: "2026-12-10"}})
	if err := view.ValidateCatalog(5); err != nil {
		t.Fatal(err)
	}
	items := view.Hero.RingRow.Items
	if items[0].ValueText != "64" || items[0].Title != "Энергия" || items[1].ValueText != "78" || items[1].Caption != "" {
		t.Fatalf("values of today %+v", items)
	}
	// Last night's sleep is not in yet: the newest one keeps its date.
	if items[2].ValueText != "7 ч 20 мин" || items[2].Caption != "10 декабря" {
		t.Fatalf("sleep of another day %+v", items[2])
	}
	more := view.Blocks[0].RingRow.Items
	if more[0].ValueText != groupThousands("8412", "ru") || more[0].Caption != "" || more[0].Fraction != nil || more[1].ValueText != formatDuration(42, "ru") || more[1].Caption != "10 декабря" {
		t.Fatalf("steps and minutes %+v", more)
	}
	assertScreenGolden(t, view, "v5_widget_composed.json")
}

func TestWidgetNeverShowsZeroForMissingValues(t *testing.T) {
	const day = "2026-12-11"
	for _, lang := range []string{"en", "ru", "sr"} {
		view := BuildWidget(TodayInput{Catalog: 5, Lang: lang, GeneratedAt: now, Briefing: health.BriefingResponse{Date: day, Today: day}}, WidgetActivity{})
		if err := view.ValidateCatalog(5); err != nil {
			t.Fatal(err)
		}
		if len(view.Blocks) != 2 || view.Blocks[0].ID != "widget.activity" || view.Blocks[1].ID != "widget.tiles" {
			t.Fatalf("no verdict must leave no conclusion: %+v", view.Blocks)
		}
		for _, item := range append(view.Hero.RingRow.Items, view.Blocks[0].RingRow.Items...) {
			if item.ValueText != "—" || item.Fraction != nil || item.AsOf != "" || item.Caption != "" {
				t.Errorf("%s: missing value shown as %+v", lang, item)
			}
		}
		// The monitor is empty: only the load remains, as a dash.
		if tiles := view.Blocks[1].TileGrid.Tiles; len(tiles) != 1 || tiles[0].ID != "load" || tiles[0].ValueText != "—" || tiles[0].Fraction != nil || tiles[0].AsOf != "" || tiles[0].StateText != "" {
			t.Errorf("%s: missing load shown as %+v", lang, tiles)
		}
	}
}

func TestWidgetKeepsTheDateOfAnOlderRecovery(t *testing.T) {
	in := widgetInput("2026-12-11")
	in.Briefing.RecoveryPct = 0
	in.Briefing.ReadinessLatest = &health.DatedValue{Value: 71, Date: "2026-12-09"}
	r := BuildWidget(in, WidgetActivity{}).Hero.RingRow.Items[1]
	if r.ValueText != "71" || r.AsOf != "2026-12-09" || r.Caption != "9 декабря" {
		t.Fatalf("older recovery %+v", r)
	}
}

func TestWidgetShortStepsFromTenThousand(t *testing.T) {
	for _, tc := range []struct {
		steps             float64
		lang, full, short string
	}{
		{9999, "ru", groupThousands("9999", "ru"), ""},
		{10000, "ru", groupThousands("10000", "ru"), "10к"},
		{12900, "ru", groupThousands("12900", "ru"), "12к"},
		{12900, "en", "12,900", "12k"},
		{12900, "sr", "12.900", "12k"},
		{100500, "en", "100,500", "100k"},
	} {
		in := widgetInput("2026-12-11")
		in.Lang = tc.lang
		view := BuildWidget(in, WidgetActivity{Steps: &health.DatedValue{Value: tc.steps, Date: "2026-12-11"}})
		if err := view.ValidateCatalog(5); err != nil {
			t.Fatal(err)
		}
		if s := view.Blocks[0].RingRow.Items[0]; s.ValueText != tc.full || s.ValueShortText != tc.short {
			t.Errorf("%s %v: %q, short %q", tc.lang, tc.steps, s.ValueText, s.ValueShortText)
		}
	}
}

func TestWidgetTilesAreThoseOfToday(t *testing.T) {
	in := widgetInput("2026-12-11")
	today := BuildToday(in)
	var monitor []api.ScreenTile
	for _, b := range today.Blocks {
		if b.ID == "today.monitor" {
			monitor = b.TileGrid.Tiles
		}
	}
	tiles := BuildWidget(in, WidgetActivity{}).Blocks[1].TileGrid.Tiles
	var ids []string
	for _, tile := range tiles {
		ids = append(ids, tile.ID)
	}
	if !slices.Equal(ids, []string{"load", "resting_hr", "hrv", "spo2"}) {
		t.Fatalf("tiles %v", ids)
	}
	load, ring := tiles[0], today.Hero.RingRow.Items[1]
	if load.ValueText != "110%" || load.ValueText != ring.ValueText || *load.Fraction != 1 || load.StateText != ring.Caption || load.Title != "Нагрузка" {
		t.Fatalf("load %+v, ring %+v", load, ring)
	}
	for i, short := range []string{"61", "48", "97%"} {
		tile := tiles[i+1]
		if tile.ValueShortText != short {
			t.Errorf("%s: short %q", tile.ID, tile.ValueShortText)
		}
		tile.ValueShortText = ""
		if !slices.ContainsFunc(monitor, func(m api.ScreenTile) bool { return reflect.DeepEqual(m, tile) }) {
			t.Errorf("%s differs from Today: %+v", tile.ID, tile)
		}
	}
	// The released phone widget lists every ring_row value: it keeps its five.
	view, rings := BuildWidget(in, WidgetActivity{}), 0
	for _, b := range append(view.Blocks, *view.Hero) {
		if b.RingRow != nil {
			rings += len(b.RingRow.Items)
		}
	}
	if rings != 5 {
		t.Fatalf("%d ring values", rings)
	}
}

func TestWidgetLoadOfAnotherDayHasItsDate(t *testing.T) {
	in := widgetInput("2026-12-11")
	in.Briefing.LoadLatest = &health.DatedValue{Value: 84, Date: "2026-12-10"}
	load := BuildWidget(in, WidgetActivity{}).Blocks[1].TileGrid.Tiles[0]
	if load.Title != "Нагрузка" || load.ValueText != "84%" || load.StateText != "10 декабря" || load.AsOf != "2026-12-10" {
		t.Fatalf("older load %+v", load)
	}
}
