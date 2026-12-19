package insight

import (
	"testing"
	"time"

	"health-receiver/internal/health"
)

func TestAddOxygenDay(t *testing.T) {
	const today = "2026-12-06"
	at := time.Date(2026, 12, 6, 14, 20, 0, 0, time.UTC)
	night := func(asOf string) health.InsightMonitorTile {
		return health.InsightMonitorTile{Key: "spo2", Value: f64(93), ValueText: "93 %", UsualLow: f64(94), UsualHigh: f64(97),
			RangeText: "Обычно 94–97 %", State: "below", StateLabel: "ниже обычного", Adverse: true, AsOf: asOf, Note: "за ночь"}
	}
	run := func(tile health.InsightMonitorTile, day OxygenDay) health.InsightMonitorTile {
		tiles := []health.InsightMonitorTile{{Key: "respiratory_rate", Note: "за ночь"}, tile}
		AddOxygenDay(tiles, day, today, "ru")
		if tiles[0].Note != "за ночь" {
			t.Fatalf("another tile changed: %+v", tiles[0])
		}
		return tiles[1]
	}

	got := run(night(today), OxygenDay{Value: f64(96), At: at})
	if *got.Value != 93 || got.State != "below" || !got.Adverse || got.RangeText == "" || got.Note != "за ночь · вне сна 96 % в 14:20" {
		t.Errorf("the night stays the judged value: %+v", got)
	}
	got = run(night(today), OxygenDay{LowThreshold: intp(94), LowCount: intp(3)})
	if *got.Value != 93 || got.Note != "за ночь · замеров ниже 94 % сегодня: 3" {
		t.Errorf("repeated low readings: %+v", got)
	}
	if got = run(night(today), OxygenDay{}); got.Note != "за ночь" {
		t.Errorf("nothing to add: %+v", got)
	}

	for name, tile := range map[string]health.InsightMonitorTile{"older night": night("2026-12-05"), "no night": {Key: "spo2", State: "insufficient", Note: "за ночь"},
		"implausible night, dated but empty": {Key: "spo2", State: "insufficient", AsOf: today, Note: "за ночь"}} {
		got = run(tile, OxygenDay{Value: f64(91), At: at, LowThreshold: intp(94), LowCount: intp(2)})
		if *got.Value != 91 || got.ValueText != "91 %" || got.AsOf != today || got.StateLabel != "вне сна, 14:20" ||
			got.State != "insufficient" || got.Adverse || got.RangeText != "" || got.UsualLow != nil || got.Note != "замеров ниже 94 % сегодня: 2" {
			t.Errorf("%s: an awake value is shown without a verdict: %+v", name, got)
		}
	}
	if got = run(night("2026-12-05"), OxygenDay{}); *got.Value != 93 || got.AsOf != "2026-12-05" {
		t.Errorf("without an awake reading the older night stays: %+v", got)
	}
}
