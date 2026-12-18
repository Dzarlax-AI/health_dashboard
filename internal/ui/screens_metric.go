package ui

import (
	"context"
	"net/url"
	"strconv"
	"time"

	dbt "health-receiver/experiments/dbt_metrics"
	api "health-receiver/internal/api"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

func metricScreenParams(q url.Values) map[string]string {
	days := q.Get("days")
	if days != "7" && days != "90" {
		days = "30"
	}
	return map[string]string{"metric": q.Get("metric"), "days": days}
}

func metricScreenUnit(metric, unit string) bool {
	switch metric {
	case "step_count":
		return unit == "count"
	case "resting_heart_rate":
		return unit == "bpm" || unit == "count/min"
	case "six_min_walk_distance", "six_minute_walking_test_distance":
		return unit == "m"
	}
	return false
}

func (h *Handler) composeMetricScreen(ctx context.Context, db *storage.DB, _ string, lang string, version int, params map[string]string) (api.ScreenView, error) {
	metric := params["metric"]
	days, err := strconv.Atoi(params["days"])
	if err != nil {
		return api.ScreenView{}, err
	}
	from, to := db.EnergyHistoryWindowFor(ctx, days)
	in := screens.MetricInput{Metric: metric, Lang: lang, From: from, To: to, Days: days, GeneratedAt: time.Now()}
	end, err := time.Parse(time.DateOnly, to)
	if err != nil {
		return api.ScreenView{}, err
	}
	if version >= api.ScreenCatalogV7 {
		disabled, err := db.GetSettingStrictContext(ctx, metricV7Disabled)
		if err != nil {
			return api.ScreenView{}, err
		}
		if disabled == "true" {
			return screens.DisabledMetric(), nil
		}
		if metric != "night_heart_rate" {
			return h.composeMetricDetail(ctx, db, in, end)
		}
	}
	windowFrom := end.AddDate(0, 0, -28).Format(time.DateOnly)
	addWindow := func(points []storage.MetricQuantityPoint) {
		optional, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
		defer cancel()
		in.Window, _ = db.MetricWindow(optional, to, points)
		if in.Window != nil && in.Window.Pairs != nil {
			sources := db.MetricContextSources(optional, to, points)
			in.DayContext, _ = db.MetricDayComparison(optional, to, from, metric, sources)
		}
	}
	if metric == "night_heart_rate" {
		start, err := time.Parse(time.DateOnly, from)
		if err != nil {
			return api.ScreenView{}, err
		}
		nights, err := db.StoredNightSeriesContext(ctx, start.AddDate(0, 0, -32).Format(time.DateOnly), to)
		if err != nil {
			return api.ScreenView{}, err
		}
		for i := 0; i < days; i++ {
			date := start.AddDate(0, 0, i).Format(time.DateOnly)
			if p := nights.Observation(date, "hr"); p != nil && !p.Provisional {
				in.Points = append(in.Points, storage.MetricQuantityPoint{Date: date, Qty: p.Value})
			}
		}
		if version >= api.ScreenCatalogV7 {
			in.Title = metricDisplayName(lang, metric)
			detail := screens.MetricDetail{MetricInput: in, Policy: dbt.MetricDetailPolicy{Unit: "bpm", Kind: "line", Mode: "regular", Threshold: 3}}
			if n := len(in.Points); n > 0 {
				latest := nights.Observation(in.Points[n-1].Date, "hr")
				var comparable []storage.MetricQuantityPoint
				for age := 30; age >= 0; age-- {
					date := end.AddDate(0, 0, -age).Format(time.DateOnly)
					if point := nights.Observation(date, "hr"); point != nil && !point.Provisional && point.Value > 0 {
						if point.Cohort() != latest.Cohort() {
							comparable = nil
							continue
						}
						comparable = append(comparable, storage.MetricQuantityPoint{Date: date, Qty: point.Value})
					}
				}
				optional, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
				defer cancel()
				detail.Insight, _ = db.MetricInsight(optional, to, comparable, "regular", 3)
				if detail.Insight != nil {
					addMetricContext(optional, db, &detail, comparable)
				}
			}
			return screens.BuildMetricDetail(detail), nil
		}
		if n := len(in.Points); n > 0 {
			b := nights.Baseline(in.Points[n-1].Date, "hr")
			in.Night = &b
			if b.Usability() == "" && b.N >= 7 {
				var comparable []storage.MetricQuantityPoint
				for age := 1; age <= 28; age++ {
					date := end.AddDate(0, 0, -age).Format(time.DateOnly)
					if p := nights.Observation(date, "hr"); p != nil && !p.Provisional && p.Value > 0 && p.Cohort() == b.Cohort {
						comparable = append(comparable, storage.MetricQuantityPoint{Date: date, Qty: p.Value})
					}
				}
				addWindow(comparable)
			}
		}
		return screens.BuildMetric(in), nil
	}
	switch metric {
	case "step_count", "resting_heart_rate", "six_min_walk_distance", "six_minute_walking_test_distance":
	default:
		return screens.DisabledMetric(), nil
	}
	catalog, err := db.ReadMetricCatalog(ctx, false)
	if err != nil {
		return api.ScreenView{}, err
	}
	for _, m := range catalog {
		if m.Name == metric && m.UnitStatus == storage.MetricUnitKnown && metricScreenUnit(metric, m.Units) {
			in.Title = metricDisplayName(lang, metric)
			break
		}
	}
	if in.Title == "" {
		return screens.DisabledMetric(), nil
	}
	readFrom := from
	regular := metric == "step_count" || metric == "resting_heart_rate"
	if regular && windowFrom < from {
		readFrom = windowFrom
	}
	data, err := MetricDayQuantities(ctx, db, metric, readFrom, to, "")
	if err != nil {
		return api.ScreenView{}, err
	}
	in.Points = data.Points
	for len(in.Points) > 0 && in.Points[0].Date < from {
		in.Points = in.Points[1:]
	}
	if regular && len(in.Points) > 0 {
		addWindow(data.Points)
	}
	if metric == "step_count" && len(in.Points) > 0 {
		// An optional comparison must not block access to the observed values.
		cmpCtx, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
		defer cancel()
		in.Steps, in.Hour, _ = db.StepActivityComparisonWindow(cmpCtx, end)
	}
	return screens.BuildMetric(in), nil
}
