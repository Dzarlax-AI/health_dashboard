package screens

import (
	"math"
	"strconv"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	api "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

type MetricInput struct {
	DayContext                          *storage.MetricDayContext
	Window                              *storage.MetricWindow
	Metric, Title, Lang, From, To, Hour string
	Days                                int
	GeneratedAt                         time.Time
	Points                              []storage.MetricQuantityPoint
	Steps                               *health.ActivityVsUsual
	Night                               *health.NightBaseline
}

func DisabledMetric() api.ScreenView {
	return api.ScreenView{Key: api.ScreenKeyMetric, Blocks: []api.ScreenBlock{}}
}

// BuildMetric presents only values from the canonical daily reader or the
// readiness night cohort. The graph is sparse, including measured zeroes.
func BuildMetric(in MetricInput) api.ScreenView {
	if len(in.Points) == 0 {
		return DisabledMetric()
	}
	lang := supportedLang(in.Lang)
	tx := newTexts(dbtmetrics.Presentation(), api.ScreenKeyMetric, lang)
	last := in.Points[len(in.Points)-1]
	s := api.ScreenMetricSeries{From: in.From, To: in.To, Coverage: tx.fill("coverage", "value", strconv.Itoa(len(in.Points)), "days", strconv.Itoa(in.Days))}
	number := func(v float64) string { return groupThousands(formatNumber(v, 0, lang), lang) }
	var heading, body string
	var nav *api.ScreenNavigation
	switch in.Metric {
	case "step_count":
		s.Kind, s.Unit = "bar", tx.text("steps")
		// A concurrent import may have changed the date or value between reads.
		if c := in.Steps; c != nil && c.Date == last.Date && c.Value == last.Qty && c.BaselineAvg > 0 && c.BaselineDays >= 10 && (c.Date != in.To || len(in.Hour) == 2) {
			key := "same"
			if c.PctOfUsual > 100 {
				key = "more"
			} else if c.PctOfUsual < 100 {
				key = "less"
			}
			s.Reference = tx.fill(key, "delta", strconv.Itoa(int(math.Abs(float64(c.PctOfUsual)-100))))
			heading = tx.text("personal")
			basis := "daily"
			if c.Date == in.To {
				basis = "hourly"
			}
			avg := number(c.BaselineAvg)
			if lang == "ru" {
				avg += " " + metricPointUnit(in.Metric, lang, s.Unit, c.BaselineAvg)
			}
			body = tx.fill(basis, "caption", in.Hour, "value", avg, "days", strconv.Itoa(c.BaselineDays))
		}
	case "resting_heart_rate":
		s.Kind, s.Unit = "line", tx.text("bpm")
		heading, body = tx.text("related"), tx.text("resting")
		nav = &api.ScreenNavigation{Kind: api.ScreenNavigationOpenMetric, Metric: "night_heart_rate", Label: tx.text("night")}
	case "night_heart_rate":
		s.Kind, s.Unit = "line", tx.text("bpm")
		in.Title = tx.text("night")

		if b := in.Night; b != nil && b.Usability() == "" && b.N >= 7 && b.Mean > 0 {
			s.Reference = tx.fill("night_mean", "value", number(b.Mean), "days", strconv.Itoa(b.N))
		}
	case "six_min_walk_distance", "six_minute_walking_test_distance":
		s.Kind, s.Unit = "points", tx.text("metres")

	default:
		return DisabledMetric()
	}
	if w := in.Window; w != nil && s.Kind != "points" {
		quantity := func(v float64) string { return number(v) + " " + metricPointUnit(in.Metric, lang, s.Unit, v) }
		if w.Low != nil && w.High != nil && math.Round(*w.High) > math.Round(*w.Low) {
			key := "band"
			if in.Metric == "step_count" {
				key = "band_steps"
			}
			low, high := math.Round(*w.Low), math.Round(*w.High)
			s.Band = &api.ScreenMetricBand{Low: low, High: high, Label: tx.fill(key, "value", number(low)+"–"+quantity(high))}
		}
		if w.Pairs != nil && w.Recent != nil && w.Previous != nil {
			key := "week"
			if number(*w.Recent) == number(*w.Previous) {
				key = "steady_week"
			}
			s.Trend = tx.fill(key, "value", quantity(*w.Recent), "caption", quantity(*w.Previous))
			if *w.Pairs < 7 {
				s.Trend += " " + tx.fill("paired", "days", strconv.Itoa(*w.Pairs))
			}
			if c := in.DayContext; c != nil {
				s.Trend += "\n\n" + detailContext(tx, in.Metric, lang, c, quantity)
			}
			if in.Metric == "resting_heart_rate" && last.Date == in.To && s.Band != nil {
				if math.Round(last.Qty) < s.Band.Low {
					s.Trend += "\n\n" + tx.text("below_band")
				} else if math.Round(last.Qty) > s.Band.High {
					s.Trend += "\n\n" + tx.text("above_band")
				}
			}

		}
	}
	for _, p := range in.Points {
		value := number(p.Qty)
		if s.Kind == "points" && math.Trunc(p.Qty) != p.Qty {
			value = formatNumber(p.Qty, 1, lang)
		}
		s.Points = append(s.Points, api.ScreenMetricPoint{Date: p.Date, Value: p.Qty, Text: value + " " + metricPointUnit(in.Metric, lang, s.Unit, p.Qty)})
	}
	v := api.ScreenView{
		Key: api.ScreenKeyMetric, Enabled: true, Catalog: api.ScreenCatalogV6,
		Lang: lang, Title: in.Title, Date: last.Date, GeneratedAt: in.GeneratedAt.UTC().Format(time.RFC3339),
		Params: map[string]string{"metric": in.Metric, "days": strconv.Itoa(in.Days)},
		Range:  &api.ScreenRange{Param: "days", Options: []int{7, 30, 90}, Selected: in.Days},
		Blocks: []api.ScreenBlock{{ID: "metric.series", Type: api.ScreenBlockMetricSeries, MetricSeries: &s}},
	}
	if body != "" {
		v.Blocks = append(v.Blocks, api.ScreenBlock{ID: "metric.context", Title: heading, Type: api.ScreenBlockText, Navigation: nav, Text: &api.ScreenText{Paragraphs: []string{body}}})
	}
	about := map[string]string{"step_count": "about_steps", "resting_heart_rate": "about_rest", "night_heart_rate": "about_night", "six_min_walk_distance": "walk", "six_minute_walking_test_distance": "walk"}
	v.Blocks = append(v.Blocks, api.ScreenBlock{ID: "metric.about", Title: tx.text("about"), Type: api.ScreenBlockText, Text: &api.ScreenText{Paragraphs: []string{tx.text(about[in.Metric])}}})
	return v
}

func metricPointUnit(metric, lang, unit string, qty float64) string {
	if metric != "step_count" {
		return unit
	}
	n := int(math.Round(qty)) % 100
	if lang == "en" && qty == 1 {
		return "step"
	}
	if lang == "sr" && n%10 == 1 && n != 11 {
		return "korak"
	}
	if lang != "ru" {
		return unit
	}
	if n < 11 || n > 14 {
		switch n % 10 {
		case 1:
			return "шаг"
		case 2, 3, 4:
			return "шага"
		}
	}
	return "шагов"
}

func detailContext(tx texts, metric, lang string, c *storage.MetricDayContext, quantity func(float64) string) string {
	story := tx.fill("pair_"+metric, "date", formatDayMonth(c.Date, lang), "days", formatDayMonth(c.PriorDate, lang), "value", quantity(c.Value), "caption", quantity(c.Prior))
	for _, f := range []struct {
		key   string
		delta *int
	}{{"load", c.ActiveKcal}, {"sleep", c.SleepMinutes}} {
		if f.delta == nil {
			continue
		}
		dir := "_up"
		if *f.delta < 0 {
			dir = "_down"
		}
		story += " " + tx.fill("pair_"+f.key+dir, "date", formatDayMonth(c.Eve, lang), "days", formatDayMonth(c.PriorEve, lang), "delta", groupThousands(formatNumber(math.Abs(float64(*f.delta)), 0, lang), lang))
	}
	if c.Recovery != nil && c.PriorRecovery != nil {
		story += " " + tx.fill("pair_recovery", "date", formatDayMonth(c.Date, lang), "value", strconv.Itoa(*c.Recovery), "caption", strconv.Itoa(*c.PriorRecovery))
	}
	return story
}
