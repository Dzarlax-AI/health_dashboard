package screens

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	api "health-receiver/internal/api"
	"health-receiver/internal/health"
)

// SectionInput contains the native section page and the reads for its selected window.
type SectionInput struct {
	Page        api.SectionResponse
	Lang        string
	Days        int
	GeneratedAt time.Time
	Briefing    *health.BriefingResponse
	Quantities  map[string]api.MetricQuantityResponse
	Readiness   api.ReadinessHistoryResponse
	Nights      []api.SleepNight
}

func BuildSection(in SectionInput) api.ScreenView {
	page := in.Page
	lang := supportedLang(in.Lang)
	tx := newTexts(dbtmetrics.Presentation(), api.ScreenKeySection, lang)
	view := api.ScreenView{Key: api.ScreenKeySection, Enabled: true, Catalog: api.ScreenCatalogV2, Title: page.Title, Lang: lang,
		GeneratedAt: in.GeneratedAt.UTC().Format(time.RFC3339), Params: map[string]string{"section": page.Key, "days": strconv.Itoa(in.Days)},
		Range: &api.ScreenRange{Param: "days", Options: []int{7, 30, 90}, Selected: in.Days}, Blocks: []api.ScreenBlock{}}
	details := page.Details
	if page.Key == "recovery" {
		view.Hero = sectionRecoveryHero(in, tx)
	} else if len(details) > 0 {
		first := details[0]
		view.Hero = &api.ScreenBlock{ID: "section.hero", Type: api.ScreenBlockRing, AsOf: first.AsOf, Ring: &api.ScreenRing{Caption: first.Label, ValueText: sectionReaderText(first.Value, lang)}}
		details = details[1:]
	}
	if view.Hero != nil {
		view.Date = view.Hero.AsOf
	}
	addCards := func(rows []api.SectionDetail, id string) {
		if len(rows) == 0 {
			return
		}
		var cards []api.ScreenValueCard
		for _, row := range rows {
			view.Date = max(view.Date, row.AsOf)
			trend := row.Trend
			if trend == "stable" {
				trend = "flat"
			}
			cards = append(cards, api.ScreenValueCard{Title: row.Label, ValueText: sectionReaderText(row.Value, lang), Trend: trend, Subtitle: sectionReaderText(row.Note, lang), AsOf: row.AsOf})
		}
		view.Blocks = append(view.Blocks, api.ScreenBlock{ID: id, Type: api.ScreenBlockValueCards, ValueCards: &api.ScreenValueCards{Items: cards}})
	}
	split := min(2, len(details))
	addCards(details[:split], "section.kpis")
	if page.Key == "recovery" {
		view.Blocks = append(view.Blocks, api.ScreenBlock{ID: "section.insight", Type: api.ScreenBlockInsightSlot, InsightSlot: &api.ScreenInsightSlot{Slot: "recovery"}})
	}
	if page.Summary != "" {
		view.Blocks = append(view.Blocks, sectionText("section.overview", tx.text("overview"), []string{sectionReaderText(page.Summary, lang)}))
	}
	for i := split; i < len(details); i += 2 {
		addCards(details[i:min(i+2, len(details))], "section.details."+strconv.Itoa((i-split)/2))
	}
	for _, chart := range page.Charts {
		block := sectionChart(in, chart, lang)
		view.Date = max(view.Date, block.AsOf)
		view.Blocks = append(view.Blocks, block)
	}
	if view.Date == "" {
		// Placeholders and explanatory copy alone do not constitute an observation.
		view.Hero = nil
		view.Blocks = []api.ScreenBlock{}
		return view
	}
	if len(page.Explains) > 0 {
		var paragraphs []string
		for _, ex := range page.Explains {
			paragraphs = append(paragraphs, ex.Title+"\n"+ex.Body)
		}
		view.Blocks = append(view.Blocks, sectionText("section.explains", tx.text("how_it_works"), paragraphs))
	}
	return view
}

func sectionText(id, title string, paragraphs []string) api.ScreenBlock {
	return api.ScreenBlock{ID: id, Type: api.ScreenBlockText, Text: &api.ScreenText{Title: title, Paragraphs: paragraphs}}
}

// Section responses contain localized prose with numbers already formatted by
// the legacy renderer (English decimal points and thousands separators).
var sectionNumber = regexp.MustCompile(`[0-9]+(?:,[0-9]{3})*(?:\.[0-9]+)?`)

func sectionReaderText(value, lang string) string {
	if lang == "en" {
		return value
	}
	return sectionNumber.ReplaceAllStringFunc(value, func(token string) string {
		integer, fraction, decimal := strings.Cut(token, ".")
		if strings.Contains(integer, ",") {
			integer = groupThousands(strings.ReplaceAll(integer, ",", ""), lang)
		}
		if decimal {
			return integer + "," + fraction
		}
		return integer
	})
}

func sectionRecoveryHero(in SectionInput, tx texts) *api.ScreenBlock {
	hero := &api.ScreenBlock{ID: "section.hero", Type: api.ScreenBlockRing, Ring: &api.ScreenRing{Caption: tx.text("recovery_scale"), ValueText: "—"}}
	var latest health.DatedValue
	b := in.Briefing
	if b != nil {
		if b.RecoveryPct != 0 && !b.ReadinessNoScore() {
			latest = health.DatedValue{Value: float64(b.RecoveryPct), Date: b.Date}
		} else if b.ReadinessLatest != nil {
			latest = *b.ReadinessLatest
		}
	}
	if latest.Date == "" {
		for _, p := range in.Readiness.Points {
			if !p.NoScore && p.Date > latest.Date {
				latest = health.DatedValue{Value: float64(p.Score), Date: p.Date}
			}
		}
	}
	if latest.Date != "" {
		score := math.Round(latest.Value)
		fraction := score / 100
		hero.AsOf = latest.Date
		hero.Ring.ValueText = formatNumber(score, 0, tx.lang)
		hero.Ring.Fraction = &fraction
		if b != nil && b.ReadinessExplanationKey != "" && b.Date == latest.Date {
			hero.Action = &api.ScreenAction{Kind: api.ScreenActionOpenExplanation, Key: b.ReadinessExplanationKey, Date: latest.Date, Label: tx.text("why")}
		}
	}
	return hero
}

func sectionChart(in SectionInput, c api.SectionChart, lang string) api.ScreenBlock {
	if c.Stacked {
		sleepTexts := newTexts(dbtmetrics.Presentation(), api.ScreenKeySleep, lang)
		b := sleepStagesChart(sleepTexts, in.Nights, "")
		if b == nil {
			chart := &api.ScreenChartStacked{Unit: api.ScreenUnitHours, Points: []api.ScreenStackedPoint{}}
			for _, stage := range stageOrder {
				chart.Series = append(chart.Series, api.ScreenChartSeries{Stage: stage, Label: sleepTexts.stage(stage)})
			}
			b = &api.ScreenBlock{Type: api.ScreenBlockChartStacked, ChartStacked: chart}
		}
		for _, point := range b.ChartStacked.Points {
			b.AsOf = max(b.AsOf, point.Date)
		}
		b.ID, b.Title = "section.chart.sleep_stages", c.Label
		return *b
	}
	id := c.Metric
	unit := c.Unit
	points := []api.ScreenValuePoint{}
	var axis *api.ScreenAxis
	if c.Virtual {
		id, unit = "readiness", "score"
		low, high := 0.0, 100.0
		axis = &api.ScreenAxis{Min: &low, Max: &high}
		for _, p := range in.Readiness.Points {
			if !p.NoScore {
				points = append(points, api.ScreenValuePoint{Date: p.Date, Values: map[string]float64{id: float64(p.Score)}, Text: strconv.Itoa(p.Score)})
			}
		}
	} else {
		q := in.Quantities[id]
		if q.AxisMin != nil || q.AxisMax != nil {
			axis = &api.ScreenAxis{Min: q.AxisMin, Max: q.AxisMax}
		}
		switch unit {
		case "":
			unit = "steps" // the activity step chart has no axis suffix
		case "%":
			unit = "percent"
		case "min":
			unit = "minutes"
		case "br/min", "ml/kg/min":
			unit = "number"
		}
		for _, p := range q.Points {
			text := formatValueUnit(p.Qty, unit, lang)
			switch unit {
			case "percent":
				text += "%"
			case "minutes":
				text += " " + map[string]string{"en": "min", "ru": "мин", "sr": "min"}[lang]
			case "number":
				text += " " + c.Unit
			}
			points = append(points, api.ScreenValuePoint{Date: p.Date, Values: map[string]float64{id: p.Qty}, Text: text})
		}
	}
	series := []api.ScreenValueSeries{{ID: id, Label: c.Label, ColorToken: c.ColorToken}}
	block := api.ScreenBlock{ID: "section.chart." + id, Title: c.Label}
	for _, point := range points {
		block.AsOf = max(block.AsOf, point.Date)
	}
	if c.Type == "bar" {
		block.Type = api.ScreenBlockChartBar
		block.ChartBar = &api.ScreenChartBar{Unit: unit, Series: series, Points: points, Axis: axis}
	} else {
		block.Type = api.ScreenBlockChartLine
		block.ChartLine = &api.ScreenChartLine{Unit: unit, Series: series, Points: points, Axis: axis, Area: true}
	}
	return block
}
