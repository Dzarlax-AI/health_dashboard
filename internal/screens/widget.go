package screens

import (
	"cmp"
	"math"
	"slices"
	"strings"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	api "health-receiver/internal/api"
	"health-receiver/internal/health"
)

// WidgetActivity holds the newest daily sums the widget may show; nil means
// the person has none in the days that were read.
type WidgetActivity struct {
	Steps, ExerciseMinutes *health.DatedValue
}

// BuildWidget is the short form of Today for a phone widget: energy, recovery
// and sleep in the order the widget shows them, steps and exercise minutes as
// further choices for its main number, and the conclusion of the day. The first
// three come from the same parts as Today, so the two cannot disagree. Titles
// stay short: a value of another day has its date in the caption. A missing
// value is a dash without an arc, never 0. Steps and minutes have no arc: they
// have no natural maximum.
func BuildWidget(in TodayInput, activity WidgetActivity) api.ScreenView {
	view := BuildToday(in)
	catalog := dbtmetrics.Presentation()
	tx := newTexts(catalog, api.ScreenKeyToday, view.Lang)
	b, date := in.Briefing, view.Date
	day := cmp.Or(b.Today, date)
	caption := func(asOf string, preliminary bool) string {
		if asOf != "" && asOf != day {
			return formatDayMonth(asOf, tx.lang)
		}
		if preliminary {
			return tx.text("preliminary")
		}
		return ""
	}

	recovery := api.ScreenRingItem{ID: "recovery", Title: tx.text("recovery"), ValueText: "—", Navigation: todayDestination("section", "recovery", tx.text("recovery"))}
	if r := nightRecovery(b, day); r != nil {
		fraction := min(1, max(0, r.value/100))
		recovery.ValueText, recovery.Fraction, recovery.AsOf = formatNumber(math.Round(r.value), 0, tx.lang), &fraction, r.date
		recovery.Caption = caption(r.date, r.preliminary)
	}

	ring := view.Hero.RingRow.Items[0]
	title := newTexts(catalog, api.ScreenKeyEnergy, tx.lang).text("title")
	energy := api.ScreenRingItem{ID: "energy", Title: title, ValueText: ring.ValueText, Fraction: ring.Fraction, AsOf: ring.AsOf,
		Caption: caption(ring.AsOf, false), Navigation: todayDestination("energy", "", title)}

	sleep := api.ScreenRingItem{ID: "sleep", Title: tx.text("night_sleep"), ValueText: "—", Navigation: todayDestination("sleep", "", tx.text("night_sleep"))}
	rows, _ := nightRows(tx, b, day, true)
	for _, row := range rows {
		if row.Icon == "moon" {
			c := b.SleepDurationComparison
			sleep.ValueText, sleep.AsOf = row.ValueText, row.AsOf
			sleep.Caption = caption(row.AsOf, c != nil && c.WakeDate == row.AsOf && c.Preliminary())
		}
	}

	load := view.Hero.RingRow.Items[1]
	tiles := widgetTiles(in, view)
	view.Key, view.Labels, view.RefreshAfterSeconds = api.ScreenKeyWidget, nil, 0
	view.Hero = &api.ScreenBlock{ID: "widget.hero", Type: api.ScreenBlockRingRow, AsOf: date, RingRow: &api.ScreenRingRow{Items: []api.ScreenRingItem{energy, recovery, sleep}}}
	trends := newTexts(catalog, api.ScreenKeyTrends, tx.lang)
	sum := func(id, metric, title string, v *health.DatedValue, format func(float64) string) api.ScreenRingItem {
		item := api.ScreenRingItem{ID: id, Title: title, ValueText: "—", Navigation: &api.ScreenNavigation{Kind: api.ScreenNavigationOpenMetric, Metric: metric, Label: title}}
		if v != nil {
			item.ValueText, item.AsOf, item.Caption = format(v.Value), v.Date, caption(v.Date, false)
		}
		return item
	}
	steps := sum("steps", "step_count", trends.text("metric_steps"), activity.Steps, func(v float64) string {
		return groupThousands(formatNumber(math.Round(v), 0, tx.lang), tx.lang)
	})
	if activity.Steps != nil {
		steps.ValueShortText = shortThousands(math.Round(activity.Steps.Value), tx.lang)
	}
	view.Blocks = []api.ScreenBlock{{ID: "widget.activity", Type: api.ScreenBlockRingRow, AsOf: date, RingRow: &api.ScreenRingRow{Items: []api.ScreenRingItem{
		steps,
		sum("exercise", "apple_exercise_time", trends.text("metric_exercise"), activity.ExerciseMinutes, func(v float64) string {
			return formatDuration(int(math.Round(v)), tx.lang)
		}),
	}}}}
	title = trends.text("metric_load")
	tiles = append([]api.ScreenTile{{ID: "load", Title: title, ValueText: load.ValueText, Fraction: load.Fraction, AsOf: load.AsOf,
		StateText: cmp.Or(caption(load.AsOf, false), load.Caption), Navigation: todayDestination("energy", "", title)}}, tiles...)
	view.Blocks = append(view.Blocks, api.ScreenBlock{ID: "widget.tiles", Type: api.ScreenBlockTileGrid, AsOf: date, TileGrid: &api.ScreenTileGrid{Tiles: tiles}})
	// Without a verdict the widget shows the values alone.
	if v := in.Insights.Verdict; v != nil && v.Title != "" {
		view.Blocks = append(view.Blocks, api.ScreenBlock{ID: "widget.verdict", Type: api.ScreenBlockCallout, AsOf: date, Callout: &api.ScreenCallout{Title: v.Title, Body: v.Reason, Tone: "neutral"}})
	}
	return view
}

// widgetTiles are the pulse, HRV and SpO2 tiles of the health monitor of
// Today, unchanged. They go into a tile_grid, not into the ring rows: the
// released phone widget lists every ring_row value and skips other blocks.
func widgetTiles(in TodayInput, today api.ScreenView) (out []api.ScreenTile) {
	units := map[string]string{}
	for _, m := range in.Insights.Monitor {
		units[m.Key] = m.Unit
	}
	for _, b := range today.Blocks {
		if b.ID != "today.monitor" || b.TileGrid == nil {
			continue
		}
		for _, key := range []string{"resting_hr", "hrv", "spo2"} {
			i := slices.IndexFunc(b.TileGrid.Tiles, func(t api.ScreenTile) bool { return t.ID == key })
			if i < 0 {
				continue
			}
			tile := b.TileGrid.Tiles[i]
			short := strings.TrimSpace(strings.TrimSuffix(tile.ValueText, units[key]))
			if units[key] == "%" && short != tile.ValueText {
				short += "%"
			}
			if short != tile.ValueText {
				tile.ValueShortText = short
			}
			out = append(out, tile)
		}
	}
	return out
}
