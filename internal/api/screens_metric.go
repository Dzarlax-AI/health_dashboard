package api

import (
	"errors"
	"math"
	"slices"
	"strings"
	"time"
)

const ScreenBlockMetricSeries = "metric_series"

// ScreenMetricSeries uses calendar dates, including days without points.
// Reference describes the latest observation only, never the selected historical point.
type ScreenMetricSeries struct {
	Signed        bool                `json:"signed,omitempty"`
	LastAvailable string              `json:"last_available,omitempty"`
	Band          *ScreenMetricBand   `json:"band,omitempty"`
	Trend         string              `json:"trend,omitempty"`
	Unit          string              `json:"unit"`
	Kind          string              `json:"kind"`
	From          string              `json:"from"`
	To            string              `json:"to"`
	Coverage      string              `json:"coverage"`
	Reference     string              `json:"reference,omitempty"`
	Points        []ScreenMetricPoint `json:"points"`
}
type ScreenMetricBand struct {
	Low   float64 `json:"low"`
	High  float64 `json:"high"`
	Label string  `json:"label"`
}
type ScreenMetricPoint struct {
	Date  string  `json:"date"`
	Value float64 `json:"value"`
	Text  string  `json:"text"`
}

func (s ScreenMetricSeries) validate(catalog int) error {
	records := s.Kind == "records"
	if catalog < ScreenCatalogV7 && (records || s.Signed || s.LastAvailable != "") {
		return errors.New("extended metric series requires catalog 7")
	}
	if records && (s.Band != nil || s.Signed || s.Trend != "" || s.Reference != "") {
		return errors.New("invalid record metadata")
	}
	if s.LastAvailable != "" && (!isDate(s.LastAvailable) || s.LastAvailable >= s.From || s.Points == nil || len(s.Points) != 0 || s.Band != nil || s.Trend != "" || s.Reference != "") {
		return errors.New("invalid last available date")
	}
	if (s.Kind != "bar" && s.Kind != "line" && s.Kind != "points" && !records) || strings.TrimSpace(s.Unit) == "" || strings.TrimSpace(s.Coverage) == "" || !isDate(s.From) || !isDate(s.To) || (len(s.Points) == 0 && s.LastAvailable == "") {
		return errors.New("invalid metric series metadata")
	}
	if b := s.Band; b != nil && (!((s.Signed || b.Low >= 0) && b.High > b.Low) || math.IsInf(b.Low, 0) || math.IsInf(b.High, 1) || strings.TrimSpace(b.Label) == "") {
		return errors.New("invalid personal band")
	}
	prev := ""
	for _, p := range s.Points {
		if !isDate(p.Date) || p.Date <= prev || p.Date < s.From || p.Date > s.To || math.IsInf(p.Value, 0) || math.IsNaN(p.Value) || (!s.Signed && p.Value < 0) || strings.TrimSpace(p.Text) == "" {
			return errors.New("invalid or unordered metric point")
		}
		prev = p.Date
	}
	return nil
}

func (v ScreenView) validateMetricScreen(catalog int) error {
	var series *ScreenMetricSeries
	for _, b := range v.Blocks {
		if b.Type != ScreenBlockMetricSeries {
			continue
		}
		if v.Key != ScreenKeyMetric || series != nil {
			return errors.New("metric_series only belongs once on metric")
		}
		series = b.MetricSeries
	}
	if v.Key != ScreenKeyMetric {
		return nil
	}
	if catalog < ScreenCatalogV6 || v.Hero != nil || v.Params["metric"] == "" || v.Title == "" || series == nil || v.Range == nil || !slices.Equal(v.Range.Options, []int{7, 30, 90}) {
		return errors.New("incomplete metric screen")
	}
	latest := series.LastAvailable
	if n := len(series.Points); n > 0 {
		latest = series.Points[n-1].Date
	}
	from, err := time.Parse(time.DateOnly, series.From)
	if err != nil || !slices.Contains(v.Range.Options, v.Range.Selected) || from.AddDate(0, 0, v.Range.Selected-1).Format(time.DateOnly) != series.To || latest != v.Date {
		return errors.New("metric dates must agree with selected window and latest point")
	}
	return nil
}
