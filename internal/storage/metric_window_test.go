package storage

import (
	"testing"
	"time"
)

func TestMetricWindowPairedDays(t *testing.T) {
	db, done := testDB(t)
	defer done()
	end := time.Date(2031, 3, 30, 0, 0, 0, 0, time.UTC)
	read := func(ages ...int) *MetricWindow {
		t.Helper()
		var points []MetricQuantityPoint
		for _, age := range ages {
			points = append(points, MetricQuantityPoint{Date: end.AddDate(0, 0, -age).Format(time.DateOnly), Qty: float64(100 - age)})
		}
		w, err := db.MetricWindow(t.Context(), end.Format(time.DateOnly), points)
		if err != nil || w == nil {
			t.Fatalf("window %v, %v", w, err)
		}
		return w
	}
	w := read(-1, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 29)
	if w.Low == nil || w.High == nil || w.Pairs == nil || *w.Low != 89.25 || *w.High != 95.75 || *w.Pairs != 7 || *w.Recent != 96 || *w.Previous != 89 {
		t.Fatalf("wrong completed dates: %+v", w)
	}
	w = read(1, 2, 3, 4, 5, 7, 8, 9, 10, 11, 12, 13)
	if w.Low != nil || w.Pairs == nil || *w.Pairs != 5 || *w.Recent != 97 || *w.Previous != 90 {
		t.Fatal("must match weekdays across gaps")
	}
	w = read(1, 2, 3, 4, 7, 8, 9, 10, 11, 12, 13)
	if w.Low != nil || w.Pairs != nil {
		t.Fatal("insufficient pairs")
	}
	w = read(8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21)
	if w.Low != nil || w.Pairs != nil {
		t.Fatal("stale window")
	}
}
