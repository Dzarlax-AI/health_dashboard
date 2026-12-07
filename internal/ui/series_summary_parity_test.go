package ui

import (
	"context"
	"math"
	"testing"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

func TestSeriesSummaryMatchesGoOracles(t *testing.T) {
	db, _, cleanup := testTenantDB(t)
	defer cleanup()
	nan, inf := math.NaN(), math.Inf(1)
	cases := map[string][]storage.DataPoint{
		"single":       {{Date: "2031-01-01", Qty: 5}},
		"ascending":    {{Date: "2031-01-01", Qty: 4}, {Date: "2031-01-02", Qty: 10}, {Date: "2031-01-03", Qty: 7}},
		"negative":     {{Date: "2031-01-01", Qty: -3}, {Date: "2031-01-02", Qty: -1.5}, {Date: "2031-01-03", Qty: 2}},
		"decimals":     {{Date: "2031-01-01", Qty: 0.1}, {Date: "2031-01-02", Qty: 0.2}, {Date: "2031-01-03", Qty: 0.3}},
		"non-finite":   {{Date: "2031-01-01", Qty: nan}, {Date: "2031-01-02", Qty: 3}, {Date: "2031-01-03", Qty: inf}, {Date: "2031-01-04", Qty: 9}},
		"only-nonfin":  {{Date: "2031-01-01", Qty: nan}},
		"empty":        nil,
		"zero-last":    {{Date: "2031-01-01", Qty: 8}, {Date: "2031-01-02", Qty: 0}},
		"large-window": nil,
	}
	var big []storage.DataPoint
	for i := 0; i < 200; i++ {
		big = append(big, storage.DataPoint{Date: "d" + string(rune('A'+i%26)), Qty: math.Sin(float64(i)) * 1000})
	}
	cases["large-window"] = big
	got, err := db.SummarizeSeries(context.Background(), cases)
	if err != nil {
		t.Fatal(err)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1e-9 }
	for name, points := range cases {
		want := clientapi.NewMetricDataSummary(points, "AVG")
		s, ok := got[name]
		if want == nil {
			if ok {
				t.Errorf("%s: expected no summary, got %+v", name, s)
			}
			continue
		}
		if !ok {
			t.Errorf("%s: missing summary", name)
			continue
		}
		if s.Points != want.Points || !near(s.Avg, want.Avg) || !near(s.Min, want.Min) || !near(s.Max, want.Max) || !near(s.Last, want.Last) {
			t.Errorf("%s: sql=%+v oracle=%+v", name, s, *want)
		}
		var sum float64
		for _, p := range points {
			if !math.IsNaN(p.Qty) && !math.IsInf(p.Qty, 0) {
				sum += p.Qty
			}
		}
		if !near(s.Sum, sum) {
			t.Errorf("%s: sum=%v want %v", name, s.Sum, sum)
		}
	}
}

func TestSeriesChangeMatchesReadinessChange(t *testing.T) {
	db, _, cleanup := testTenantDB(t)
	defer cleanup()
	cases := map[string][]health.ReadinessPoint{
		"empty":     nil,
		"single":    {{Date: "2031-01-01", Score: 50}},
		"two":       {{Date: "2031-01-01", Score: 50}, {Date: "2031-01-02", Score: 71}},
		"down":      {{Date: "2031-01-01", Score: 60}, {Date: "2031-01-02", Score: 1}, {Date: "2031-01-03", Score: 52}},
		"flat":      {{Date: "2031-01-01", Score: 0}, {Date: "2031-01-09", Score: 0}},
		"late-edit": {{Date: "2031-01-01", Score: 40}, {Date: "2031-01-02", Score: 45}, {Date: "2031-01-03", Score: 100}},
	}
	series := map[string][]storage.DataPoint{}
	for name, pts := range cases {
		for _, p := range pts {
			series[name] = append(series[name], storage.DataPoint{Date: p.Date, Qty: float64(p.Score)})
		}
	}
	got, err := db.SummarizeSeries(context.Background(), series)
	if err != nil {
		t.Fatal(err)
	}
	for name, pts := range cases {
		want := clientapi.NewReadinessChange(pts)
		s, ok := got[name]
		if want == nil {
			if ok && s.HasChange {
				t.Errorf("%s: expected no change, got %+v", name, s)
			}
			continue
		}
		if !ok || !s.HasChange || s.FirstDate != want.FromDate || s.LastDate != want.ToDate ||
			int(s.First) != want.FromScore || int(s.Last) != want.ToScore || int(s.Delta) != want.Delta {
			t.Errorf("%s: sql=%+v oracle=%+v", name, s, *want)
		}
	}
}

func TestSeriesSummaryPerSource(t *testing.T) {
	db, _, cleanup := testTenantDB(t)
	defer cleanup()
	got, err := db.SummarizeSeries(context.Background(), map[string][]storage.DataPoint{
		storage.SeriesSummaryGroupAll: {{Date: "d1", Qty: 10}, {Date: "d2", Qty: 20}, {Date: "d1", Qty: 30}},
		"Watch":                       {{Date: "d1", Qty: 10}, {Date: "d2", Qty: 20}},
		"Ring":                        {{Date: "d1", Qty: 30}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if all := got[storage.SeriesSummaryGroupAll]; all.Points != 3 || all.Sum != 60 || all.Avg != 20 || all.Min != 10 || all.Max != 30 {
		t.Fatalf("all: %+v", all)
	}
	if w := got["Watch"]; w.Sum != 30 || w.Avg != 15 || w.Last != 20 {
		t.Fatalf("watch: %+v", w)
	}
	if r := got["Ring"]; r.Points != 1 || r.HasChange || r.Sum != 30 {
		t.Fatalf("ring: %+v", r)
	}
}
