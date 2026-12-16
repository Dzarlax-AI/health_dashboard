package storage

import (
	"context"
	"fmt"
	"math"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// TrendPeriodPoint is one daily value of a trends metric. A missing day has
// no point; a measured 0 is a point with Value 0.
type TrendPeriodPoint struct {
	Metric, Date string
	Value        float64
}

// TrendPeriodRow is the comparison of one metric: the last completed period
// [CurFrom, CurTo] against the previous equal period [PrevFrom, PrevTo].
// Need is the minimum number of days with data in each period. Delta and
// Threshold are nil when a period has too few days. Status is better, worse,
// up, down, stable or insufficient. Rank orders the noticeable changes (1 is
// the most noticeable) and is nil for stable and insufficient rows.
type TrendPeriodRow struct {
	Metric                              string
	CurFrom, CurTo, PrevFrom, PrevTo    string
	Days, Need, CurDays, PrevDays       int
	CurMean, PrevMean, Delta, Threshold *float64
	Status                              string
	Rank                                *int
}

// TrendPeriodCompare runs dbt trend_period_compare_v1. endDay is the last
// completed tenant-local day; points after it are ignored by the macro.
func (s *DB) TrendPeriodCompare(ctx context.Context, endDay string, days int, policy *dbtmetrics.TrendsPolicy, points []TrendPeriodPoint) ([]TrendPeriodRow, error) {
	if policy == nil || len(policy.Metrics) == 0 {
		return nil, nil
	}
	if days < 1 {
		return nil, fmt.Errorf("trend period: days %d", days)
	}
	if _, err := time.Parse(time.DateOnly, endDay); err != nil {
		return nil, err
	}
	n := len(policy.Metrics)
	keys, ords, mins, goods, adverses := make([]string, n), make([]int32, n), make([]float64, n), make([]string, n), make([]string, n)
	for i, m := range policy.Metrics {
		keys[i], ords[i], mins[i], goods[i], adverses[i] = m.Key, int32(i), m.MinDelta, m.Good, m.Adverse
	}
	metrics, dates, values := make([]string, 0, len(points)), make([]string, 0, len(points)), make([]float64, 0, len(points))
	for _, p := range points {
		if math.IsNaN(p.Value) || math.IsInf(p.Value, 0) {
			continue
		}
		if _, err := time.Parse(time.DateOnly, p.Date); err != nil {
			return nil, err
		}
		metrics, dates, values = append(metrics, p.Metric), append(dates, p.Date), append(values, p.Value)
	}
	rows, err := s.pool.Query(ctx, dbtmetrics.TrendPeriodCompareSQL, endDay, days, policy.SDFactor, policy.MinShare, policy.MinDays,
		keys, ords, mins, goods, adverses, metrics, dates, values)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrendPeriodRow
	for rows.Next() {
		var r TrendPeriodRow
		if err := rows.Scan(&r.Metric, &r.CurFrom, &r.CurTo, &r.PrevFrom, &r.PrevTo, &r.Days, &r.Need, &r.CurDays, &r.PrevDays,
			&r.CurMean, &r.PrevMean, &r.Delta, &r.Threshold, &r.Status, &r.Rank); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
