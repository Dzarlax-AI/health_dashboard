package screens

import (
	"cmp"
	"math"
	"strconv"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// buildTrendsOverview is the trends screen: the most noticeable change of the
// last completed period, the per-metric comparison with the previous equal
// period, today's recovery apart, and both histories with their day
// coverage. Every number comes from dbt trend_period_compare_v1. Catalog v10
// renders the comparison block and chart coverage; v2-v9 clients receive the
// same facts as text, list rows and chart captions, so released apps show the
// overview without an update.
func buildTrendsOverview(in TrendsInput) clientapi.ScreenView {
	tx := newTexts(dbtmetrics.Presentation(), clientapi.ScreenKeyTrends, supportedLang(in.Lang))
	today := cmp.Or(in.Briefing.Today, in.Briefing.Date)
	days := strconv.Itoa(in.Days)
	view := clientapi.ScreenView{
		Key: clientapi.ScreenKeyTrends, Enabled: true, Catalog: min(in.Catalog, clientapi.ScreenCatalogV10),
		Lang: tx.lang, Title: tx.text("title"),
		GeneratedAt: in.GeneratedAt.UTC().Format(time.RFC3339), Date: today,
		Params: map[string]string{"days": days},
		Range:  &clientapi.ScreenRange{Param: "days", Options: []int{7, 30, 90}, Selected: in.Days},
		Blocks: []clientapi.ScreenBlock{},
	}
	rich := in.Catalog >= clientapi.ScreenCatalogV10
	if cmpBlock, headline, ok := trendsComparisonBlocks(tx, in); ok {
		view.Blocks = append(view.Blocks, headline)
		if rich {
			view.Blocks = append(view.Blocks, cmpBlock)
		} else {
			view.Blocks = append(view.Blocks, comparisonAsKnownBlocks(cmpBlock)...)
		}
	}

	from := ""
	if t, err := time.Parse(time.DateOnly, today); err == nil {
		from = t.AddDate(0, 0, -(in.Days - 1)).Format(time.DateOnly)
	}
	var points []health.ReadinessPoint
	for _, p := range health.ScoredReadinessPoints(in.History.Points) {
		if p.Date >= from && p.Date <= today {
			points = append(points, p)
		}
	}
	if len(points) > 0 {
		latest := points[len(points)-1]
		label := tx.text("today")
		if latest.Date != today {
			label = tx.text("latest")
		}
		stat := clientapi.ScreenStat{Label: label, ValueText: formatNumber(float64(latest.Score), 0, tx.lang), AsOf: latest.Date}
		badgeLabel := cmp.Or(in.Briefing.ReadinessTodayLabel, in.Briefing.ReadinessLabel)
		if latest.Date == in.Briefing.Date && badgeLabel != "" {
			stat.Badge = &clientapi.ScreenBadge{Text: badgeLabel, Tone: trendsBadgeTone(cmp.Or(in.Briefing.ReadinessTodayBand, in.Briefing.ReadinessBand))}
		}
		chart := trendsChart(tx, points, days)
		withCoverage(chart.ChartLine, tx.fill("coverage", "days", strconv.Itoa(len(points)), "total", days), rich)
		view.Blocks = append(view.Blocks, clientapi.ScreenBlock{ID: "trends.readiness", Type: clientapi.ScreenBlockStat, Stat: &stat}, chart)
	}
	if sleep, ok := trendsSleepChart(tx, in.Nights, from, today, days, rich); ok {
		view.Blocks = append(view.Blocks, sleep)
	}
	if sections := trendsSections(tx, in.Sections); sections != nil {
		view.Blocks = append(view.Blocks, *sections)
	}
	return view
}

// trendsComparisonBlocks returns the comparison block and the headline
// callout. ok is false when dbt returned no rows.
func trendsComparisonBlocks(tx texts, in TrendsInput) (clientapi.ScreenBlock, clientapi.ScreenBlock, bool) {
	if len(in.Compare) == 0 {
		return clientapi.ScreenBlock{}, clientapi.ScreenBlock{}, false
	}
	policy := map[string]dbtmetrics.TrendsMetric{}
	if p := dbtmetrics.Presentation().TrendsPolicy; p != nil {
		for _, m := range p.Metrics {
			policy[m.Key] = m
		}
	}
	first := in.Compare[0]
	days := strconv.Itoa(first.Days)
	c := clientapi.ScreenComparison{
		From: first.CurFrom, To: first.CurTo, PreviousFrom: first.PrevFrom, PreviousTo: first.PrevTo,
		PeriodText: formatDayMonth(first.CurFrom, tx.lang) + " – " + formatDayMonth(first.CurTo, tx.lang),
		Note:       tx.text("compare_note"),
		ValueLabel: tx.text("value_label"), BaselineLabel: tx.text("baseline_label"), ChangeLabel: tx.text("change_label"),
	}
	var top *clientapi.ScreenComparisonRow
	need, anyStable := first.Need, false
	for _, r := range in.Compare {
		m := policy[r.Metric]
		row := clientapi.ScreenComparisonRow{
			ID: r.Metric, Label: tx.text("metric_" + r.Metric), Status: r.Status, StatusText: tx.text("status_" + r.Status),
			Tone: comparisonTone(r.Status), Trend: comparisonTrend(r),
			Days: r.Days, DaysWithData: r.CurDays, PreviousDaysWithData: r.PrevDays,
			CoverageText: tx.fill("coverage", "days", strconv.Itoa(r.CurDays), "total", strconv.Itoa(r.Days)),
			Navigation:   comparisonNavigation(r.Metric, tx),
		}
		if r.CurMean != nil {
			row.ValueText = formatTrendValue(*r.CurMean, m, tx.lang)
		}
		if r.PrevMean != nil {
			row.BaselineText = formatTrendValue(*r.PrevMean, m, tx.lang)
		}
		if r.Delta != nil && r.CurMean != nil && r.PrevMean != nil {
			// The change is the difference of the shown values, so the row
			// never reads "72 against 63, +8". dbt's unrounded delta decides
			// the status and the rank.
			row.ChangeText = formatTrendDelta(roundTrend(*r.CurMean, m)-roundTrend(*r.PrevMean, m), m, tx.lang)
		}
		c.Rows = append(c.Rows, row)
		if r.Rank != nil && *r.Rank == 1 {
			top = &c.Rows[len(c.Rows)-1]
		}
		anyStable = anyStable || r.Status == clientapi.ScreenComparisonStable
	}
	block := clientapi.ScreenBlock{ID: "trends.compare", Type: clientapi.ScreenBlockComparison, Title: tx.fill("compare", "days", days), Comparison: &c}

	callout := clientapi.ScreenCallout{Tone: "neutral"}
	switch {
	case top != nil:
		key := "headline_up"
		if top.Trend == "down" {
			key = "headline_down"
		}
		callout.Title = tx.fill(key, "name", top.Label, "days", days)
		callout.Body = tx.fill("headline_body", "value", top.ValueText, "baseline", top.BaselineText, "coverage", top.CoverageText)
		callout.Tone, callout.Navigation = top.Tone, top.Navigation
	case anyStable:
		callout.Title, callout.Body = tx.text("headline_stable"), tx.fill("headline_stable_body", "days", days)
	default:
		callout.Title, callout.Body = tx.text("headline_insufficient"), tx.fill("headline_insufficient_body", "need", strconv.Itoa(need))
	}
	headline := clientapi.ScreenBlock{ID: "trends.headline", Type: clientapi.ScreenBlockCallout, Callout: &callout}
	return block, headline, true
}

func comparisonTone(status string) string {
	switch status {
	case clientapi.ScreenComparisonBetter:
		return "positive"
	case clientapi.ScreenComparisonWorse:
		return "warning"
	}
	return "neutral"
}

func comparisonTrend(r storage.TrendPeriodRow) string {
	switch {
	case r.Status == clientapi.ScreenComparisonInsufficient:
		return ""
	case r.Status == clientapi.ScreenComparisonStable || r.Delta == nil || *r.Delta == 0:
		return "flat"
	case *r.Delta > 0:
		return "up"
	}
	return "down"
}

func comparisonNavigation(metric string, tx texts) *clientapi.ScreenNavigation {
	switch metric {
	case "readiness":
		return &clientapi.ScreenNavigation{Kind: clientapi.ScreenNavigationOpenScreen, Screen: "section", Label: tx.text("metric_readiness"), Params: map[string]string{"section": "recovery"}}
	case "sleep_duration":
		return &clientapi.ScreenNavigation{Kind: clientapi.ScreenNavigationOpenScreen, Screen: "sleep", Label: tx.text("metric_sleep_duration")}
	case "energy":
		return &clientapi.ScreenNavigation{Kind: clientapi.ScreenNavigationOpenScreen, Screen: "energy", Label: tx.text("metric_energy")}
	case "load":
		return &clientapi.ScreenNavigation{Kind: clientapi.ScreenNavigationOpenScreen, Screen: "energy", Label: tx.text("metric_load")}
	case "day_stress":
		return &clientapi.ScreenNavigation{Kind: clientapi.ScreenNavigationOpenScreen, Screen: "energy", Label: tx.text("metric_day_stress")}
	case "steps":
		return &clientapi.ScreenNavigation{Kind: clientapi.ScreenNavigationOpenMetric, Metric: "step_count", Label: tx.text("metric_steps")}
	case "exercise":
		return &clientapi.ScreenNavigation{Kind: clientapi.ScreenNavigationOpenMetric, Metric: "apple_exercise_time", Label: tx.text("metric_exercise")}
	}
	return nil
}

// minutesPer is how many minutes one unit of the metric holds: durations
// (hours, minutes) are shown as whole minutes.
func minutesPer(m dbtmetrics.TrendsMetric) float64 {
	switch m.Unit {
	case "h":
		return 60
	case "min":
		return 1
	}
	return 0
}

// roundTrend rounds half away from zero to what the reader sees: whole
// minutes for durations, the policy's decimals otherwise.
func roundTrend(v float64, m dbtmetrics.TrendsMetric) float64 {
	if per := minutesPer(m); per > 0 {
		return math.Round(v*per) / per
	}
	scale := math.Pow(10, float64(m.Decimals))
	return math.Round(v*scale) / scale
}

// formatTrendValue writes durations as hours and minutes, steps with the
// thousands separator and other units with the policy's decimals.
func formatTrendValue(v float64, m dbtmetrics.TrendsMetric, lang string) string {
	if per := minutesPer(m); per > 0 {
		return formatDuration(int(math.Round(v*per)), lang)
	}
	s := formatNumber(roundTrend(v, m), m.Decimals, lang)
	switch m.Unit {
	case "steps":
		s = groupThousands(s, lang)
	case "percent":
		// The delta stays a bare number: it is percentage points.
		s += "\u00a0%"
	}
	return s
}

func formatTrendDelta(v float64, m dbtmetrics.TrendsMetric, lang string) string {
	per := minutesPer(m)
	if per == 0 {
		s := formatSigned(v, m.Decimals, lang)
		if m.Unit == "steps" {
			sign, body := "", s
			if strings.HasPrefix(s, "+") || strings.HasPrefix(s, "−") {
				sign, body = s[:len(s)-len(strings.TrimLeft(s, "+−"))], strings.TrimLeft(s, "+−")
			}
			s = sign + groupThousands(body, lang)
		}
		return s
	}
	minutes := int(math.Round(math.Abs(v) * per))
	if minutes == 0 {
		return formatDuration(0, lang)
	}
	sign := "+"
	if v < 0 {
		sign = "−"
	}
	return sign + formatDuration(minutes, lang)
}

func trendsSleepChart(tx texts, nights []clientapi.SleepNight, from, to, days string, rich bool) (clientapi.ScreenBlock, bool) {
	zero := 0.
	chart := clientapi.ScreenChartLine{
		Unit: clientapi.ScreenUnitHours, Axis: &clientapi.ScreenAxis{Min: &zero},
		Series:  []clientapi.ScreenValueSeries{{ID: "sleep", Label: tx.text("sleep_series"), ColorToken: "sleep"}},
		Caption: tx.fill("period", "value", days), AccessibilityLabel: tx.text("sleep_history"),
	}
	for _, n := range nights {
		if n.AsleepHours == nil || n.Date < from || n.Date > to {
			continue
		}
		chart.Points = append(chart.Points, clientapi.ScreenValuePoint{Date: n.Date, Values: map[string]float64{"sleep": *n.AsleepHours},
			Text: formatDuration(int(math.Round(*n.AsleepHours*60)), tx.lang)})
	}
	if len(chart.Points) == 0 {
		return clientapi.ScreenBlock{}, false
	}
	withCoverage(&chart, tx.fill("coverage", "days", strconv.Itoa(len(chart.Points)), "total", days), rich)
	return clientapi.ScreenBlock{ID: "trends.sleep_history", Type: clientapi.ScreenBlockChartLine, Title: tx.text("sleep_history"), ChartLine: &chart}, true
}

// withCoverage sets coverage_text for catalog v10 and appends the same text
// to the caption for older catalogs.
func withCoverage(c *clientapi.ScreenChartLine, coverage string, rich bool) {
	if rich {
		c.CoverageText = coverage
		return
	}
	if c.Caption == "" {
		c.Caption = coverage
	} else {
		c.Caption += " · " + coverage
	}
}

// comparisonAsKnownBlocks renders a comparison with catalog v2 blocks: the
// periods and note as text, one list row per metric with the current value,
// and the baseline, change, status and coverage in the subtitle.
func comparisonAsKnownBlocks(b clientapi.ScreenBlock) []clientapi.ScreenBlock {
	c := b.Comparison
	paragraphs := []string{c.PeriodText}
	if c.Note != "" {
		paragraphs = append(paragraphs, c.Note)
	}
	list := clientapi.ScreenList{}
	for _, r := range c.Rows {
		row := clientapi.ScreenListRow{Title: r.Label, Tone: r.Tone, Navigation: r.Navigation, ValueText: r.ValueText}
		parts := []string{}
		if r.BaselineText != "" {
			parts = append(parts, labelled(c.BaselineLabel, r.BaselineText), labelled(c.ChangeLabel, r.ChangeText))
		}
		row.Subtitle = strings.Join(append(parts, r.StatusText, r.CoverageText), " · ")
		if row.ValueText == "" {
			row.ValueText = r.StatusText
			row.Subtitle = r.CoverageText
		}
		list.Rows = append(list.Rows, row)
	}
	return []clientapi.ScreenBlock{
		{ID: "trends.compare_period", Type: clientapi.ScreenBlockText, Title: b.Title, Text: &clientapi.ScreenText{Paragraphs: paragraphs}},
		{ID: "trends.compare", Type: clientapi.ScreenBlockList, List: &list},
	}
}

func labelled(label, value string) string {
	if label == "" {
		return value
	}
	return label + " " + value
}
