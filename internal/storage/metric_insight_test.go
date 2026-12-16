package storage

import (
	"math"
	"testing"
	"time"
)

func TestMetricInsightSelector(t *testing.T) {
	db, done := testDB(t)
	defer done()
	end := time.Date(2031, 1, 3, 0, 0, 0, 0, time.UTC)
	point := func(age int, v float64) MetricQuantityPoint {
		return MetricQuantityPoint{Date: end.AddDate(0, 0, -age).Format(time.DateOnly), Qty: v}
	}
	check := func(mode, code string, min float64, pts ...MetricQuantityPoint) *MetricInsight {
		t.Helper()
		r, err := db.MetricInsight(t.Context(), end.Format(time.DateOnly), pts, mode, min)
		if err != nil || r == nil || r.Code != code {
			t.Fatalf("mode %s expected %q got %+v err=%v", mode, code, r, err)
		}
		return r
	}
	pts := []MetricQuantityPoint{point(-1, 100), point(0, 0), point(1, 5), point(2, 3)}
	if r := check("daily", "previous", 2, pts...); r.Value != 5 || r.Prior != 3 || r.Date != pts[2].Date || r.PriorDate != pts[3].Date {
		t.Fatal(r)
	}
	if r := check("regular", "previous", 5, pts...); r.Value != 0 || r.Prior != 5 {
		t.Fatal(r)
	}
	check("regular", "", 6, pts...)
	check("regular", "previous", 0.2, point(0, 36.3), point(1, 36.1))
	check("regular", "", 0, point(0, 4), point(0, 9), point(1, 5))
	check("regular", "", 0, point(0, 4), point(1, 9), point(1, 9), point(2, 2))
	check("regular", "", 0, point(2, 4), point(3, 1))
	check("regular", "", 0, point(0, 4), point(8, 1))
	check("regular", "", math.NaN(), pts...)
	check("category", "", 0, pts...)
	check("dates", "dates", 1, point(0, 0), point(8, 0))
	check("dates", "", 1, point(0, 3), point(1, 0))
	check("logged", "", 1, point(0, 30), point(1, 10))
	check("logged", "previous", 1, point(0, 30), point(1, 10), point(2, 20))
	check("sparse", "", 0, point(1, 2), point(4, 2), point(5, 7))
	check("sparse", "", 0, point(1, 2), point(90, 7))
	if r := check("sparse", "previous", 0, point(63, 0.2), point(4, -0.3), point(48, 0.1)); r.PriorDate != point(48, 0).Date || r.Value != -0.3 || r.Prior != 0.1 {
		t.Fatal(r)
	}
	pts = nil
	for i := 0; i <= 28; i++ {
		pts = append(pts, point(i, 10))
	}
	pts[0].Qty = -3
	if r := check("regular", "low", 1, pts...); r.Low == nil || *r.Low != 10 || r.Prior != 10 || r.Value != -3 {
		t.Fatal(r)
	}
	pts[0].Qty = 20
	check("regular", "high", 1, pts...)
	check("regular", "previous", 1, pts[:14]...)
	for i := 0; i < 7; i++ {
		pts[i].Qty = 15
	}
	if r := check("regular", "up", 5, pts[:14]...); r.Value != 15 || r.Prior != 10 || r.PriorDate != point(7, 0).Date {
		t.Fatal(r)
	}
	for i := 0; i < 7; i++ {
		pts[i].Qty = 5
	}
	check("regular", "down", 4, pts[:14]...)
	check("regular", "", 4, pts[:11]...)
	pts[7].Qty = 100
	for i := 1; i < 7; i++ {
		pts[i].Qty = 10
	}
	check("regular", "", 6, pts[:14]...)
}
