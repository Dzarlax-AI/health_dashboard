package storage

import (
	"context"
	"encoding/json"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
)

// headlineVerdict is the headline_v1 result. Steps is the evaluation record:
// thresholds, signals fired, z-scores, baselines, deltas and bounds applied.
type headlineVerdict struct {
	Key       string
	Severity  string
	Deviation string
	Metrics   []health.HeadlineMetricDelta
	Steps     json.RawMessage
}

var headlineQuery = "with inputs as (select ''::text as profile,0 as capture,$1::float8[] as rhr,$2::float8[] as hrv,$3::float8[] as sleep,$4::float8 as awake) " +
	"select coalesce(key,''),coalesce(severity,''),coalesce(metrics,'[]'::jsonb),coalesce(deviation,''),steps from (" +
	dbtmetrics.HeadlineSQL("inputs") + ") h"

// headlineVerdictSQL evaluates headline_v1 on the series the Go headline
// reads. An empty Key means no headline.
func headlineVerdictSQL(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, series health.HeadlineSeries) (headlineVerdict, error) {
	var v headlineVerdict
	var metrics []byte
	err := q.QueryRow(ctx, headlineQuery, series.RHR, series.HRV, series.Sleep, series.Awake).
		Scan(&v.Key, &v.Severity, &metrics, &v.Deviation, &v.Steps)
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(metrics, &v.Metrics); err != nil {
		return v, err
	}
	return v, nil
}

// headlineSQL is the live headline: headline_v1 on the calendar-aligned series
// of d, localised from ls. A nil result means no headline.
func (s *DB) headlineSQL(ctx context.Context, d health.RawMetrics, ls health.LangStrings) (*health.HeadlineSignal, error) {
	v, err := headlineVerdictSQL(ctx, s.pool, health.HeadlineSeriesInputs(d))
	if err != nil || v.Key == "" {
		return nil, err
	}
	return health.HeadlineFromVerdict(v.Key, v.Severity, v.Deviation, v.Metrics, ls), nil
}
