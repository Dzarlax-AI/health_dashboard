package storage

import (
	"testing"
	"time"
)

func TestMetricDayContext(t *testing.T) {
	db, done := testDB(t)
	defer done()
	end := time.Date(2031, 4, 2, 0, 0, 0, 0, time.UTC)
	point := func(age int, v float64) MetricQuantityPoint {
		return MetricQuantityPoint{Date: end.AddDate(0, 0, -age).Format(time.DateOnly), Qty: v}
	}
	var s MetricContextSeries
	for i := 0; i <= 14; i++ {
		s.Metric = append(s.Metric, point(i, 65))
	}
	s.Metric[0].Qty = 110
	s.Metric[3].Qty = 70
	compare := func() *MetricDayContext {
		t.Helper()
		c, err := db.MetricDayComparison(t.Context(), point(0, 0).Date, point(29, 0).Date, "resting_heart_rate", s)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	s.Load = []MetricQuantityPoint{point(3, 800), point(10, 300)}
	s.Sleep = []MetricQuantityPoint{point(3, 7.2), point(10, 7)}
	s.Recovery = []MetricQuantityPoint{point(3, 50)}
	if compare() != nil {
		t.Fatal("wrong load day, small change or missing score")
	}
	s.Load = append(s.Load, point(4, 600), point(11, 400))
	s.Sleep[0].Qty = 6
	s.Recovery = append(s.Recovery, point(10, 70))
	c := compare()
	if c == nil || c.Date != point(3, 0).Date || c.PriorDate != point(10, 0).Date || c.Eve != point(4, 0).Date || c.PriorEve != point(11, 0).Date || *c.SleepMinutes != -60 || *c.ActiveKcal != 200 || *c.Recovery != 50 || *c.PriorRecovery != 70 {
		t.Fatalf("misaligned context %+v", c)
	}
	s.Sleep = append(s.Sleep, s.Sleep[0])
	s.Recovery[0].Qty = 101
	if c = compare(); c == nil || c.SleepMinutes != nil || c.Recovery != nil || c.ActiveKcal == nil {
		t.Fatal("ambiguous channels should drop independently")
	}
	s.Metric[3].Qty = 66
	if compare() != nil {
		t.Fatal("trivial change")
	}
	s.Metric[3].Qty = 70
	s.Metric = s.Metric[:12]
	if compare() != nil {
		t.Fatal("insufficient pairs")
	}
}
