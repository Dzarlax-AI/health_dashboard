package screens

import (
	"math"
	"strconv"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	api "health-receiver/internal/api"
	"health-receiver/internal/storage"
)

// MetricDetail pairs a daily series with the policy used to select its fact.
type MetricDetail struct {
	MetricInput
	Policy        dbtmetrics.MetricDetailPolicy
	LastAvailable string
	Insight       *storage.MetricInsight
}

func BuildMetricDetail(in MetricDetail) api.ScreenView {
	lang := supportedLang(in.Lang)
	tx := newTexts(dbtmetrics.Presentation(), api.ScreenKeyMetric, lang)
	entry, _ := dbtmetrics.Presentation().Resolve(in.Metric)
	policy := in.Policy
	records := policy.Kind == "records"
	unit := detailUnit(policy.Unit, lang)
	if records {
		unit = tx.text("record_unit")
	} else if label := entry.UnitLabel.For(lang); label != "" {
		unit = label
	}
	decimals := 2
	if entry.Format != nil {
		decimals = entry.Format.Decimals
	}
	if in.Metric == "six_minute_walking_test_distance" || in.Metric == "six_min_walk_distance" {
		decimals = 1
	}
	quantity := func(v float64) string {
		if policy.Unit == "hr" {
			return formatDuration(int(math.Round(v*60)), lang)
		}
		if policy.Unit == "min" && v >= 60 {
			return formatDuration(int(math.Round(v)), lang)
		}
		number := formatNumber(v, decimals, lang)
		if decimals > 0 {
			number = strings.TrimRight(strings.TrimRight(number, "0"), ",.")
		}
		if entry.Format != nil && entry.Format.Thousands {
			number = groupThousands(number, lang)
		}
		return number + " " + metricPointUnit(in.Metric, lang, unit, v)
	}
	s := &api.ScreenMetricSeries{Unit: unit, Kind: policy.Kind, Signed: policy.Signed, From: in.From, To: in.To,
		Coverage: tx.fill("coverage", "value", strconv.Itoa(len(in.Points)), "days", strconv.Itoa(in.Days)), Points: []api.ScreenMetricPoint{}}
	date := in.LastAvailable
	for _, p := range in.Points {
		date = p.Date
		value, text := p.Qty, quantity(p.Qty)
		if records {
			value, text = 1, tx.text("record_day")
		}
		s.Points = append(s.Points, api.ScreenMetricPoint{Date: date, Value: value, Text: text})
	}
	if len(s.Points) == 0 {
		if date == "" || date >= in.From {
			return DisabledMetric()
		}
		s.LastAvailable = date
	}
	v := api.ScreenView{Key: api.ScreenKeyMetric, Enabled: true, Catalog: api.ScreenCatalogV7, Lang: lang, Title: in.Title, Date: date,
		GeneratedAt: in.GeneratedAt.UTC().Format(time.RFC3339), Params: map[string]string{"metric": in.Metric, "days": strconv.Itoa(in.Days)},
		Range:  &api.ScreenRange{Param: "days", Options: []int{7, 30, 90}, Selected: in.Days},
		Blocks: []api.ScreenBlock{{ID: "metric.series", Type: api.ScreenBlockMetricSeries, MetricSeries: s}}}
	// Keep the same-hour step comparison and the link between resting and night HR.
	if len(s.Points) > 0 && (in.Metric == "step_count" || in.Metric == "resting_heart_rate" || in.Metric == "night_heart_rate") {
		base := BuildMetric(in.MetricInput)
		s.Reference = base.Blocks[0].MetricSeries.Reference
		for _, block := range base.Blocks[1:] {
			if block.ID == "metric.context" {
				v.Blocks = append(v.Blocks, block)
			}
		}
	}
	if f := in.Insight; f != nil && f.Code == "dates" && len(s.Points) > 0 {
		v.Blocks = append(v.Blocks, api.ScreenBlock{ID: "metric.entries", Title: tx.text("record_unit"), Type: api.ScreenBlockText, Text: &api.ScreenText{Paragraphs: []string{tx.fill("dated_entries", "date", formatDayMonth(f.Date, lang), "days", formatDayMonth(f.PriorDate, lang))}}})
	}
	if f := in.Insight; f != nil && !records && len(s.Points) > 0 {
		if f.Low != nil && f.High != nil && *f.Low < *f.High && quantity(*f.Low) != quantity(*f.High) {
			key := "band"
			if in.Metric == "step_count" {
				key = "band_steps"
			}
			s.Band = &api.ScreenMetricBand{Low: *f.Low, High: *f.High, Label: tx.fill(key, "value", quantity(*f.Low)+" – "+quantity(*f.High))}
		}
		switch f.Code {
		case "high", "low":
			if s.Band != nil {
				s.Trend = tx.fill("fact_"+f.Code, "date", formatDayMonth(f.Date, lang))
			}
		case "up", "down", "previous":
			if quantity(f.Value) != quantity(f.Prior) {
				key := "fact_" + f.Code
				if policy.Mode == "logged" {
					key = "logged_change"
				}
				s.Trend = tx.fill(key, "date", formatDayMonth(f.Date, lang), "days", formatDayMonth(f.PriorDate, lang), "value", quantity(f.Value), "caption", quantity(f.Prior))
			}
		}
		if s.Trend == "" && s.Reference == "" && s.Band == nil && f.Low == nil && (policy.Mode == "regular" || policy.Mode == "daily") {
			s.Reference = tx.text("limited_history")
		}
	}
	if in.DayContext != nil && in.Insight != nil {
		story := detailContext(tx, in.Metric, lang, in.DayContext, quantity)
		if s.Trend == "" || in.Insight.Code == "previous" {
			s.Trend = story
		} else {
			s.Trend += "\n\n" + story
		}
	}
	about := entry.Plain.For(lang)
	if in.Metric == "night_heart_rate" {
		v.Title = tx.text("night")
		about = tx.text("about_night")
	}
	if about == "" {
		about = tx.text("raw_about")
	}
	v.Blocks = append(v.Blocks, api.ScreenBlock{ID: "metric.about", Title: tx.text("about"), Type: api.ScreenBlockText, Text: &api.ScreenText{Paragraphs: []string{about}}})
	return v
}

// detailUnit localizes display only. The series and policy always share one physical unit.
func detailUnit(unit, lang string) string {
	if lang == "ru" {
		labels := map[string]string{"m": "м", "km": "км", "cm": "см", "m/s": "м/с", "mL": "мл", "kg": "кг", "g": "г", "mg": "мг", "mcg": "мкг", "min": "мин", "hr": "ч", "kcal": "ккал", "count": "шт.", "count/hr": "в час", "count/min": "в мин", "bpm": "уд/мин", "ms": "мс", "L": "л", "L/min": "л/мин", "W": "Вт", "mmHg": "мм рт. ст.", "mg/dL": "мг/дл", "dBASPL": "дБА", "mL/kg/min": "мл/кг/мин", "kcal/hr·kg": "ккал/ч·кг", "rpm": "об/мин", "IU": "МЕ", "appleEffortScore": "балл.", "valence": "по шкале от −1 до 1"}
		if label := labels[unit]; label != "" {
			return label
		}
	}
	switch unit {
	case "degC":
		return "°C"
	case "appleEffortScore":
		if lang == "sr" {
			return "poena"
		}
		return "pts"
	case "valence":
		if lang == "sr" {
			return "na skali od −1 do 1"
		}
		return "on a scale from −1 to 1"
	}
	return unit
}
