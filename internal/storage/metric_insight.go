package storage

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// MetricInsight holds one dated comparison. For a weekly change Date and
// PriorDate are the ends of the windows and the values are paired means.
// For a deviation Prior is the crossed boundary. An empty Code means no fact.
type MetricInsight struct {
	Code, Date, PriorDate string
	Value, Prior          float64
	Low, High             *float64
}

// MetricInsight requires a caller-selected comparable source and unit.
// The threshold is an absolute difference in that unit.
func (s *DB) MetricInsight(ctx context.Context, to string, points []MetricQuantityPoint, mode string, threshold float64) (*MetricInsight, error) {
	var result MetricInsight
	if len(points) < 2 || (mode != "daily" && mode != "regular" && mode != "sparse" && mode != "dates" && mode != "logged") || threshold < 0 || math.IsNaN(threshold) || math.IsInf(threshold, 0) {
		return &result, nil
	}
	if _, err := time.Parse(time.DateOnly, to); err != nil {
		return nil, err
	}
	dates := make([]string, len(points))
	values := make([]float64, len(points))
	for i, p := range points {
		if _, err := time.Parse(time.DateOnly, p.Date); err != nil {
			return nil, err
		}
		if math.IsNaN(p.Qty) || math.IsInf(p.Qty, 0) {
			return &result, nil
		}
		dates[i], values[i] = p.Date, p.Qty
	}
	err := s.pool.QueryRow(ctx, dbtmetrics.MetricInsightSQL, to, mode, threshold, dates, values).Scan(&result.Code, &result.Date, &result.PriorDate, &result.Value, &result.Prior, &result.Low, &result.High)
	if errors.Is(err, pgx.ErrNoRows) {
		return &MetricInsight{}, nil
	}
	if err != nil {
		return nil, err
	}
	return &result, nil
}
