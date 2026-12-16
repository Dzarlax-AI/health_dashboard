package screens

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// TrendsInput carries the normalized period, the two route reads and the localized catalogue.
type TrendsInput struct {
	Lang        string
	GeneratedAt time.Time
	Days        int
	History     clientapi.ReadinessHistoryResponse
	Briefing    *health.BriefingResponse
	Sections    []clientapi.SectionCatalogueEntry
	// Overview selects the period comparison screen (composer reads two
	// periods; History then holds at least the last 2*Days+1 days). Catalog
	// is the requested catalog: v10 gets the comparison block and chart
	// coverage, v2-v9 get the same content in blocks they already render.
	Overview bool
	Catalog  int
	Compare  []storage.TrendPeriodRow
	Nights   []clientapi.SleepNight
}

// BuildTrends presents the same scored points, comparison, badge and section rows as the native view.
func BuildTrends(in TrendsInput) clientapi.ScreenView {
	if in.Overview && in.Catalog >= clientapi.ScreenCatalogV2 {
		return buildTrendsOverview(in)
	}
	tx := newTexts(dbtmetrics.Presentation(), clientapi.ScreenKeyTrends, supportedLang(in.Lang))
	today := cmp.Or(in.Briefing.Today, in.Briefing.Date)
	days := strconv.Itoa(in.Days)
	view := clientapi.ScreenView{
		Key: clientapi.ScreenKeyTrends, Enabled: true, Catalog: clientapi.ScreenCatalogV2,
		Lang: tx.lang, Title: tx.text("title"),
		GeneratedAt: in.GeneratedAt.UTC().Format(time.RFC3339), Date: today,
		Params: map[string]string{"days": days},
		Range:  &clientapi.ScreenRange{Param: "days", Options: []int{7, 30, 90}, Selected: in.Days},
		Blocks: []clientapi.ScreenBlock{},
	}
	points := health.ScoredReadinessPoints(in.History.Points)
	if len(points) > 0 {
		latest := points[len(points)-1]
		label := tx.text("today")
		if latest.Date != today {
			label = tx.text("latest")
		}
		stat := clientapi.ScreenStat{
			Label: label, ValueText: formatNumber(float64(latest.Score), 0, tx.lang), AsOf: latest.Date,
			Caption: trendsComparison(tx, in.History.Change, len(points)),
		}
		badgeLabel := cmp.Or(in.Briefing.ReadinessTodayLabel, in.Briefing.ReadinessLabel)
		if latest.Date == in.Briefing.Date && badgeLabel != "" {
			band := cmp.Or(in.Briefing.ReadinessTodayBand, in.Briefing.ReadinessBand)
			stat.Badge = &clientapi.ScreenBadge{Text: badgeLabel, Tone: trendsBadgeTone(band)}
		}
		view.Blocks = append(view.Blocks, clientapi.ScreenBlock{ID: "trends.readiness", Type: clientapi.ScreenBlockStat, Stat: &stat}, trendsChart(tx, points, days))
	}
	if sections := trendsSections(tx, in.Sections); sections != nil {
		view.Blocks = append(view.Blocks, *sections)
	}
	return view
}

func trendsSections(tx texts, sections []clientapi.SectionCatalogueEntry) *clientapi.ScreenBlock {
	var rows []clientapi.ScreenListRow
	for _, s := range sections {
		if !slices.Contains(clientapi.ScreenNavigationTargets["section"].Params["section"], s.Key) {
			continue
		}
		rows = append(rows, clientapi.ScreenListRow{
			Title: s.Title, Subtitle: s.Subtitle, Icon: s.Icon,
			Navigation: &clientapi.ScreenNavigation{
				Kind: clientapi.ScreenNavigationOpenScreen, Screen: "section", Label: s.Title,
				Params: map[string]string{"section": s.Key},
			},
		})
	}
	if len(rows) == 0 {
		return nil
	}
	return &clientapi.ScreenBlock{ID: "trends.sections", Type: clientapi.ScreenBlockList, Title: tx.text("sections"), List: &clientapi.ScreenList{Rows: rows}}
}

func trendsChart(tx texts, points []health.ReadinessPoint, days string) clientapi.ScreenBlock {
	minScore, maxScore := 0., 100.
	chart := clientapi.ScreenChartLine{
		Unit: "score", Area: true, Axis: &clientapi.ScreenAxis{Min: &minScore, Max: &maxScore},
		Series:  []clientapi.ScreenValueSeries{{ID: "readiness", Label: tx.text("series"), ColorToken: "readiness"}},
		Caption: tx.fill("period", "value", days), AccessibilityLabel: tx.text("history"),
	}
	for _, p := range points {
		chart.Points = append(chart.Points, clientapi.ScreenValuePoint{Date: p.Date, Values: map[string]float64{"readiness": float64(p.Score)}, Text: formatNumber(float64(p.Score), 0, tx.lang)})
	}
	return clientapi.ScreenBlock{ID: "trends.history", Type: clientapi.ScreenBlockChartLine, Title: tx.text("history"), ChartLine: &chart}
}

func trendsComparison(tx texts, change *clientapi.ReadinessChange, count int) string {
	if change == nil {
		if count < 2 {
			return tx.text("no_trend")
		}
		return ""
	}
	n := change.Delta
	if n == 0 {
		return tx.text("unchanged")
	}
	direction := "higher"
	if n < 0 {
		n = -n
		direction = "lower"
	}
	form := "many"
	if tx.lang == "en" {
		if n == 1 {
			form = "one"
		}
	} else if n%100 < 11 || n%100 > 14 {
		switch n % 10 {
		case 1:
			form = "one"
		case 2, 3, 4:
			form = "few"
		}
	}
	return tx.fill(direction+"_"+form, "delta", formatNumber(float64(n), 0, tx.lang))
}

func trendsBadgeTone(band string) string {
	switch strings.ToLower(band) {
	case "optimal", "strong", "good":
		return "positive"
	case "fair", "moderate", "medium":
		return "warning"
	case "low", "poor":
		return "negative"
	}
	return "neutral"
}
