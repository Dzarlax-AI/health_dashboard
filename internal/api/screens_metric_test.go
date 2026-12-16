package api

import (
	"math"
	"testing"
)

func TestMetricSeriesRejectsInconsistentScreens(t *testing.T) {
	for name, mutate := range map[string]func(*ScreenView, *ScreenMetricSeries){
		"wrong key":       func(v *ScreenView, _ *ScreenMetricSeries) { v.Key = ScreenKeySleep },
		"missing payload": func(v *ScreenView, _ *ScreenMetricSeries) { v.Blocks[0].MetricSeries = nil },
		"wrong window":    func(_ *ScreenView, s *ScreenMetricSeries) { s.From = "2026-11-15" },
		"duplicate":       func(_ *ScreenView, s *ScreenMetricSeries) { s.Points[1].Date = s.Points[0].Date },
		"nonfinite":       func(_ *ScreenView, s *ScreenMetricSeries) { s.Points[0].Value = math.Inf(1) },
		"invalid date":    func(_ *ScreenView, s *ScreenMetricSeries) { s.Points[0].Date = "2026-11-31" },
		"unformatted":     func(_ *ScreenView, s *ScreenMetricSeries) { s.Points[0].Text = " " },
		"unknown visual":  func(_ *ScreenView, s *ScreenMetricSeries) { s.Kind = "pie" },
		"stale date":      func(v *ScreenView, _ *ScreenMetricSeries) { v.Date = "2026-12-13" },
		"two series": func(v *ScreenView, _ *ScreenMetricSeries) {
			b := v.Blocks[0]
			b.ID = "other"
			v.Blocks = append(v.Blocks, b)
		},
	} {
		t.Run(name, func(t *testing.T) {
			v, _ := decodeScreenFixture(t, "testdata/screens/v6_steps_ru.json", true)
			if err := v.ValidateCatalog(6); err != nil {
				t.Fatal(err)
			}
			mutate(&v, v.Blocks[0].MetricSeries)
			if v.ValidateCatalog(6) == nil {
				t.Fatal("invalid metric screen accepted")
			}
		})
	}
}
