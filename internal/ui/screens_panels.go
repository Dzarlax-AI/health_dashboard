package ui

import (
	"context"
	"log"
	"math"
	"strings"
	"time"

	api "health-receiver/internal/api"
	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

// sleepBriefing is the capture behind the night card and the quality panel. It
// is read only for a night they can belong to, today's or yesterday's; a failed
// read leaves both out and keeps the rest of the screen.
func sleepBriefing(ctx context.Context, db *storage.DB, in screens.SleepInput) *health.BriefingResponse {
	if in.Latest == nil {
		return nil
	}
	today := db.TodayContext(ctx)
	if day, err := time.Parse(time.DateOnly, today); err != nil || in.Latest.Date != today && in.Latest.Date != day.AddDate(0, 0, -1).Format(time.DateOnly) {
		return nil
	}
	b, err := db.GetHealthBriefingForScreenContext(ctx, in.Lang)
	if err != nil {
		log.Printf("screens: sleep: briefing: %v", err)
		return nil
	}
	return b
}

func sleepPanels(ctx context.Context, db *storage.DB, in screens.SleepInput) []explain.ExplanationView {
	b := in.Briefing
	var need *insight.ResultSleepNeed
	if b != nil && b.Date == in.Latest.Date {
		need, _ = db.PublishedSleepNeed(ctx, b)
	}
	return presentSleepPanels(in, b, need)
}

// The duration card uses the same canonical night as the ring. Quality must
// also match the briefing's selected total and source before it can join it.
func presentSleepPanels(in screens.SleepInput, b *health.BriefingResponse, need *insight.ResultSleepNeed) []explain.ExplanationView {
	n, c := in.Latest, in.Comparison
	if n == nil {
		return nil
	}
	var panels []explain.ExplanationView
	if c != nil && c.WakeDate == n.Date && c.Status == health.SleepComparisonAvailable && c.DurationMinutes != nil && *c.DurationMinutes > 0 && c.ReferenceMinutes != nil && *c.ReferenceMinutes > 0 {
		env := c.Envelope()
		panels = append(panels, explain.PresentSleepDuration(env.Date, env.RuleVersion, *env.SleepDuration, explain.DefaultCatalog, in.Lang))
	}
	if b == nil || b.Date != n.Date || b.Sleep == nil || b.Sleep.LatestDate != n.Date || n.AsleepHours == nil || b.Sleep.LatestTotal == nil || math.Abs(*n.AsleepHours-*b.Sleep.LatestTotal) > 1e-4 || n.Source == nil || *n.Source == "" {
		return panels
	}
	if c != nil && (c.WakeDate != n.Date || c.Source != "" && c.Source != *n.Source || c.DurationMinutes != nil && int(math.Round(*n.AsleepHours*60)) != *c.DurationMinutes) {
		return panels
	}
	matches := 0
	for _, s := range b.Sleep.Sources {
		if math.Abs(s.Total-*n.AsleepHours) < 1e-4 {
			if s.Source != *n.Source {
				return panels
			}
			matches++
		}
	}
	if matches != 1 {
		return panels
	}
	if q := b.SleepQuality; q != nil && q.ScorePct != nil && q.Confidence != health.SleepQualityConfidenceMissing {
		panels = append(panels, explain.PresentSleepScore(n.Date, q, explain.DefaultCatalog, in.Lang))
	}
	if need != nil && need.Hours != nil && *need.Hours > 0 {
		panels = append(panels, explain.PresentSleepNeed(n.Date, need, explain.DefaultCatalog, in.Lang))
	}
	return panels
}

func activityPanels(in *screens.SectionInput, c *health.ActivityVsUsual, hour, today string) []explain.ExplanationView {
	points := in.Quantities["step_count"].Points
	if c == nil || len(points) == 0 || c.Date > today {
		return nil
	}
	// Hourly sums retain fractional steps while the daily reader can round to whole steps.
	lastPoint := points[len(points)-1]
	if math.Round(lastPoint.Qty) != math.Round(c.Value) || math.Abs(lastPoint.Qty-c.Value) > .5 {
		return nil
	}
	aligned := *c
	aligned.Value = lastPoint.Qty
	v := screens.BuildMetric(screens.MetricInput{Metric: "step_count", Lang: in.Lang, Steps: &aligned, Hour: hour, To: today, Points: points})
	series := v.Blocks[0].MetricSeries
	if series.Reference == "" || len(v.Blocks) < 2 || v.Blocks[1].ID != "metric.context" {
		return nil
	}
	last := series.Points[len(series.Points)-1]
	title := metricDisplayName(in.Lang, "step_count")
	// A rolling daily average is not a comparison at the last observed hour.
	in.Page.Summary = ""
	if len(in.Page.Details) > 0 && in.Page.Details[0].Label == health.GetStrings(in.Lang)["lbl_steps"] {
		in.Page.Details = in.Page.Details[1:]
	}
	in.Page.Details = append([]api.SectionDetail{{Label: title, Value: last.Text, AsOf: last.Date}}, in.Page.Details...)
	t := explain.NewTexts(explain.DefaultCatalog, in.Lang)
	return []explain.ExplanationView{{Key: "activity", Date: last.Date, Title: v.Blocks[1].Title, Value: explain.ExplanationValue{Text: last.Text}, Status: "calculated", RuleVersion: "activity_vs_usual_v1", Lang: in.Lang, Blocks: []explain.ExplanationBlock{
		{Type: explain.BlockSummary, Level: 1, Text: series.Reference},
		{Type: explain.BlockText, Level: 2, Text: strings.Join(v.Blocks[1].Text.Paragraphs, " ")},
		{Type: explain.BlockFacts, Level: 3, Items: []explain.ExplanationItem{{Label: title, Text: last.Text}, {Label: t.Get("panel.days"), Text: t.Int(c.BaselineDays)}}},
	}}}
}

func (h *Handler) cardioPanels(ctx context.Context, db *storage.DB, in *screens.SectionInput, to string) []explain.ExplanationView {
	end, err := time.Parse(time.DateOnly, to)
	if err != nil {
		return nil
	}
	optional, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	disabled, err := db.GetSettingStrictContext(optional, metricV7Disabled)
	if err != nil || disabled == "true" {
		return nil
	}
	catalog, err := db.ReadMetricCatalog(optional, false)
	if err != nil {
		return nil
	}
	var metrics []api.ScreenView
	for _, chart := range in.Page.Charts {
		v, err := composeCatalogMetric(optional, db, catalog, screens.MetricInput{Metric: chart.Metric, Lang: in.Lang, From: end.AddDate(0, 0, -89).Format(time.DateOnly), To: to, Days: 90, GeneratedAt: in.GeneratedAt}, end)
		if err != nil {
			return nil
		}
		if v.Enabled {
			metrics = append(metrics, v)
		}
	}
	return presentCardioPanels(in, metrics)
}

func presentCardioPanels(in *screens.SectionInput, metrics []api.ScreenView) []explain.ExplanationView {
	var items []explain.ExplanationItem
	var summary, date, firstDate string
	for _, v := range metrics {
		if len(v.Blocks) == 0 {
			continue
		}
		s := v.Blocks[0].MetricSeries
		if s == nil || len(s.Points) == 0 || s.Kind == "records" {
			continue
		}
		p := s.Points[len(s.Points)-1]
		observed := in.Quantities[v.Params["metric"]].Points
		if len(observed) > 0 && (observed[len(observed)-1].Date != p.Date || observed[len(observed)-1].Qty != p.Value) {
			return nil
		}
		if len(items) == 0 {
			firstDate = p.Date
		}
		date = max(date, p.Date)
		detail := screens.ObservationDate(p.Date, in.Lang)
		if s.Band != nil {
			detail += " · " + s.Band.Label
		}
		if s.Trend != "" {
			if summary == "" {
				summary = v.Title + " · " + s.Trend
			} else {
				detail += "\n" + s.Trend
			}
		}
		items = append(items, explain.ExplanationItem{Label: v.Title, Text: p.Text, Detail: detail})
	}
	if len(items) == 0 {
		return nil
	}
	t := explain.NewTexts(explain.DefaultCatalog, in.Lang)
	if summary == "" {
		summary = t.Get("panel.recent")
	}
	in.Page.Summary = ""
	in.Page.Details = []api.SectionDetail{{Label: items[0].Label, Value: items[0].Text, AsOf: firstDate}}
	return []explain.ExplanationView{{Key: "cardio", Date: date, Lang: in.Lang, RuleVersion: "metric_insight_v1", Title: t.Get("panel.cardio"), Status: "calculated", Blocks: []explain.ExplanationBlock{
		{Type: explain.BlockSummary, Level: 1, Text: summary},
		{Type: explain.BlockFacts, Level: 2, Items: items},
	}}}
}
