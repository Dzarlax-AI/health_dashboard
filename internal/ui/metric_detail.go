package ui

import (
	"context"
	"math"
	"time"

	dbt "health-receiver/experiments/dbt_metrics"
	api "health-receiver/internal/api"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

const metricV7Disabled = "screen_config_metric_v7_disabled"

// Unknown or ambiguous units get a presence-only timeline. No category codes
// are averaged for display and a missing day never becomes an absent symptom.
func detailPolicy(m storage.MetricSummary) dbt.MetricDetailPolicy {
	e, ok := dbt.Presentation().Resolve(m.Name)
	if ok && e.Detail != nil && m.UnitStatus == storage.MetricUnitKnown &&
		(e.Detail.Unit == m.Units || metricScreenUnit(m.Name, m.Units)) {
		return *e.Detail
	}
	return dbt.MetricDetailPolicy{Kind: "records", Mode: "none"}
}

func (h *Handler) composeMetricDetail(ctx context.Context, db *storage.DB, base screens.MetricInput, end time.Time) (api.ScreenView, error) {
	catalog, err := db.ReadMetricCatalog(ctx, false)
	if err != nil {
		return api.ScreenView{}, err
	}
	return composeCatalogMetric(ctx, db, catalog, base, end)
}
func composeCatalogMetric(ctx context.Context, db *storage.DB, catalog []storage.MetricSummary, base screens.MetricInput, end time.Time) (api.ScreenView, error) {
	var item storage.MetricSummary
	for _, m := range catalog {
		if m.Name == base.Metric {
			item = m
			break
		}
	}
	if item.Name == "" {
		return screens.DisabledMetric(), nil
	}
	base.Title = metricDisplayName(base.Lang, item.Name)
	in := screens.MetricDetail{MetricInput: base, Policy: detailPolicy(item), LastAvailable: item.Max}
	start := in.From
	if in.Policy.Mode == "daily" || in.Policy.Mode == "regular" {
		start = min(start, end.AddDate(0, 0, -30).Format(time.DateOnly))
	}
	data, err := MetricDayQuantities(ctx, db, item.Name, start, in.To, "")
	if err != nil {
		return api.ScreenView{}, err
	}
	for _, p := range data.Points {
		if p.Date < in.From {
			continue
		}
		if p.Qty < 0 && !in.Policy.Signed && in.Policy.Kind != "records" {
			return screens.DisabledMetric(), nil
		}
		in.Points = append(in.Points, p)
	}
	if len(in.Points) == 0 || in.Policy.Mode == "none" {
		return screens.BuildMetricDetail(in), nil
	}
	optional, cancel := context.WithTimeout(ctx, 700*time.Millisecond)
	defer cancel()
	if in.Policy.Mode == "dates" {
		// Suppress raw values for categorical events. Only distinct dates matter.
		dates := make([]storage.MetricQuantityPoint, len(in.Points))
		for j, p := range in.Points {
			dates[j].Date = p.Date
		}
		in.Insight, _ = db.MetricInsight(optional, in.To, dates, "dates", 0)
		return screens.BuildMetricDetail(in), nil
	}
	if item.Name == "step_count" {
		in.Steps, in.Hour, _ = db.StepActivityComparisonWindow(optional, end)
	}
	// A day with an ambiguous source is excluded from comparisons, not the chart.
	// Compare only the most recent uninterrupted source cohort.
	sources, err := db.MetricDataBySourceForContractContext(optional, item.Name, start, in.To+" 23:59:59", "day", data.Agg, false)
	if err != nil {
		return screens.BuildMetricDetail(in), nil
	}
	var nights map[string]storage.SleepNightSource
	if in.Policy.Mode == "regular" {
		nights, err = db.SleepNightSources(optional, start, in.To+" 23:59:59")
		if err != nil {
			return screens.BuildMetricDetail(in), nil
		}
	}
	comparable := detailCohort(data.Points, sources, nights)
	if len(comparable) > 0 {
		in.Insight, _ = db.MetricInsight(optional, in.To, comparable, in.Policy.Mode, in.Policy.Threshold)
		if in.Insight != nil && (item.Name == "step_count" || item.Name == "resting_heart_rate") {
			addMetricContext(optional, db, &in, comparable)
		}
	}
	return screens.BuildMetricDetail(in), nil
}

func detailCohort(points []storage.MetricQuantityPoint, sources []storage.SourceDataPoints, nights map[string]storage.SleepNightSource) []storage.MetricQuantityPoint {
	type observation struct {
		source string
		value  float64
	}
	byDate := make(map[string]observation)
	for _, src := range sources {
		for _, p := range src.Points {
			if _, exists := byDate[p.Date]; exists {
				byDate[p.Date] = observation{}
				continue
			}
			byDate[p.Date] = observation{src.Source, p.Qty}
		}
	}
	start := len(points)
	var current string
	for start > 0 {
		p := points[start-1]
		obs := byDate[p.Date]
		if obs.source == "" || math.Abs(obs.value-p.Qty) > 1e-5*math.Max(1, math.Abs(p.Qty)) || (current != "" && current != obs.source) || (nights != nil && nights[p.Date].Source != obs.source) {
			break
		}
		current = obs.source
		start--
	}
	return points[start:]
}

// When the main selector is silent, keep a confirmed weekday comparison from the pilot.
func addMetricContext(ctx context.Context, db *storage.DB, in *screens.MetricDetail, points []storage.MetricQuantityPoint) {
	f := in.Insight
	if f.Code != "" && f.Code != "previous" && f.Code != "up" && f.Code != "down" {
		return
	}
	c, _ := db.MetricDayComparison(ctx, in.To, in.From, in.Metric, db.MetricContextSources(ctx, in.To, points))
	if c == nil {
		return
	}
	if f.Code == "previous" && (f.Date != c.Date || f.PriorDate != c.PriorDate) {
		return
	}
	if (f.Code == "up" || f.Code == "down") && (c.Date > f.Date || c.Date <= f.PriorDate || (c.Value > c.Prior) != (f.Code == "up")) {
		return
	}
	in.DayContext = c
}
