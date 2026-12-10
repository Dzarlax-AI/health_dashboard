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

// headlineNightQuery is headlineQuery for readiness formula 5: headline_v2 on the night series.
var headlineNightQuery = "with inputs as (select ''::text as profile,0 as capture,$1::text as target_date,$2::jsonb as night_hr,$3::jsonb as night_hrv,$4::float8[] as sleep,$5::float8 as awake) " +
	"select coalesce(key,''),coalesce(severity,''),coalesce(metrics,'[]'::jsonb),coalesce(deviation,''),steps from (" +
	dbtmetrics.HeadlineV2SQL("inputs") + ") h"

type headlineQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// headlineVerdictSQL evaluates headline_v1 on the series the Go headline
// reads. An empty Key means no headline.
func headlineVerdictSQL(ctx context.Context, q headlineQuerier, series health.HeadlineSeries) (headlineVerdict, error) {
	return scanHeadlineVerdict(q.QueryRow(ctx, headlineQuery, series.RHR, series.HRV, series.Sleep, series.Awake))
}

// headlineNightVerdictSQL evaluates headline_v2, the headline of readiness formula 5, on the night series.
func headlineNightVerdictSQL(ctx context.Context, q headlineQuerier, series health.HeadlineNightSeries) (headlineVerdict, error) {
	hr, err := json.Marshal(series.NightHR)
	if err != nil {
		return headlineVerdict{}, err
	}
	hrv, err := json.Marshal(series.NightHRV)
	if err != nil {
		return headlineVerdict{}, err
	}
	return scanHeadlineVerdict(q.QueryRow(ctx, headlineNightQuery, series.Date, json.RawMessage(hr), json.RawMessage(hrv), series.Sleep, series.Awake))
}

func scanHeadlineVerdict(row pgx.Row) (headlineVerdict, error) {
	var v headlineVerdict
	var metrics []byte
	err := row.Scan(&v.Key, &v.Severity, &metrics, &v.Deviation, &v.Steps)
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(metrics, &v.Metrics); err != nil {
		return v, err
	}
	return v, nil
}

// headlineSQL is the live headline, localised from ls: headline_v2 on the night series of d when d is a
// night-window input (readiness formula 5), headline_v1 on the calendar-aligned day series otherwise.
// A nil result means no headline.
func (s *DB) headlineSQL(ctx context.Context, d health.RawMetrics, ls health.LangStrings) (*health.HeadlineSignal, error) {
	var v headlineVerdict
	var err error
	if d.NightWindow {
		v, err = headlineNightVerdictSQL(ctx, s.pool, health.HeadlineNightInputs(d))
	} else {
		v, err = headlineVerdictSQL(ctx, s.pool, health.HeadlineSeriesInputs(d))
	}
	if err != nil || v.Key == "" {
		return nil, err
	}
	return health.HeadlineFromVerdict(v.Key, v.Severity, v.Deviation, v.Metrics, ls), nil
}
