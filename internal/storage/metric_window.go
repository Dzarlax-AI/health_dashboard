package storage

import (
	"context"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

type MetricWindow struct {
	Low, High, Recent, Previous *float64
	Pairs                       *int
}

// MetricWindow describes completed dates from the same canonical series as the chart.
func (s *DB) MetricWindow(ctx context.Context, today string, points []MetricQuantityPoint) (*MetricWindow, error) {
	if len(points) < 10 {
		return nil, nil
	}
	dates := make([]string, len(points))
	values := make([]float64, len(points))
	for i, p := range points {
		dates[i], values[i] = p.Date, p.Qty
	}
	var w MetricWindow
	err := s.pool.QueryRow(ctx, dbtmetrics.MetricWindowSQL, today, dates, values).Scan(&w.Low, &w.High, &w.Recent, &w.Previous, &w.Pairs)
	if err != nil {
		return nil, err
	}
	return &w, nil
}
