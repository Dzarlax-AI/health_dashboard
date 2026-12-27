package storage

import (
	"context"
	"encoding/json"
	"math"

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

func headlineNightQueryFor(macro func(string) string) string {
	return "with inputs as (select ''::text as profile,0 as capture,$1::text as target_date,$2::jsonb as night_hr,$3::jsonb as night_hrv,$4::float8[] as sleep,$5::float8 as awake) " +
		"select coalesce(key,''),coalesce(severity,''),coalesce(metrics,'[]'::jsonb),coalesce(deviation,''),steps from (" +
		macro("inputs") + ") h"
}

// headlineNightQuery is headlineQuery for the night formula: headline_v3 (readiness formula 7: headline_v2 with
// baseline freshness and the night heart-rate spread floor) on the night series.
var headlineNightQuery = headlineNightQueryFor(dbtmetrics.HeadlineV3SQL)

// headlineNightV2Query is headline_v2, the headline of readiness formulas 5 and 6 (replay and tests only).
var headlineNightV2Query = headlineNightQueryFor(dbtmetrics.HeadlineV2SQL)

type headlineQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// headlineVerdictSQL evaluates headline_v1 on the series the Go headline
// reads. An empty Key means no headline.
func headlineVerdictSQL(ctx context.Context, q headlineQuerier, series health.HeadlineSeries) (headlineVerdict, error) {
	return scanHeadlineVerdict(q.QueryRow(ctx, headlineQuery, series.RHR, series.HRV, series.Sleep, series.Awake))
}

// headlineNightVerdictSQL evaluates headline_v3, the headline of readiness formula 7, on the night series.
func headlineNightVerdictSQL(ctx context.Context, q headlineQuerier, series health.HeadlineNightSeries) (headlineVerdict, error) {
	return headlineNightVerdictWith(ctx, q, headlineNightQuery, series)
}

var headlineUsualQuery = "select coalesce(key,''),coalesce(severity,''),coalesce(metrics,'[]'::jsonb),coalesce(deviation,''),steps from (" +
	dbtmetrics.HeadlineUsualSQL("(select nullif($1::text,'') as key,$2::text as severity,$3::jsonb as metrics,$4::text as deviation,$5::jsonb as steps)",
		"(select 'night_heart_rate' as metric,$6::float8 as value union all select 'heart_rate_variability',$7::float8 union all select 'sleep_total',(select usual_hours from grid_sleep_days where date=$8::text))") + ") h"

// headlineAgainstUsual tells the verdict against the usual values every other reader shows
// (headline_usual_v1): the median of the readiness norm for the night channels, usual_hours for sleep.
func (s *DB) headlineAgainstUsual(ctx context.Context, v headlineVerdict, series health.HeadlineNightSeries) (headlineVerdict, error) {
	if v.Key == "" || v.Key == "stable" {
		return v, nil
	}
	metrics, err := json.Marshal(v.Metrics)
	if err != nil {
		return v, err
	}
	return scanHeadlineVerdict(s.pool.QueryRow(ctx, headlineUsualQuery, v.Key, v.Severity, json.RawMessage(metrics), v.Deviation, v.Steps,
		usualOfNights(health.NightChannelHR, series.Date, series.NightHR), usualOfNights(health.NightChannelHRV, series.Date, series.NightHRV), series.Date))
}

// usualOfNights is the median of the readiness norm of a night channel in its own unit, nil without a usable norm.
func usualOfNights(channel, date string, nights []health.NightValue) *float64 {
	obs := make([]health.NightObservation, 0, len(nights))
	for _, n := range nights {
		obs = append(obs, health.NightObservation{Date: n.Date, Channel: channel, Value: n.Value, Source: n.Device, Epoch: n.Epoch, Method: n.Method})
	}
	b := health.BuildNightBaseline(channel, date, obs)
	if b.Usability() != "" {
		return nil
	}
	usual := b.Median
	if b.Scale == health.NightScaleLn {
		usual = math.Exp(usual)
	}
	return &usual
}

// headlineNightVerdict is headlineNightVerdictSQL that reuses, inside a grid
// pass, the verdict of an equal input without a dated night.
func (s *DB) headlineNightVerdict(ctx context.Context, series health.HeadlineNightSeries) (headlineVerdict, error) {
	key := ""
	if len(series.NightHR) == 0 && len(series.NightHRV) == 0 {
		key = evalMemoKey("headline", series.Sleep, series.Awake)
	}
	if v, ok := gridEvalMemoGet[headlineVerdict](ctx, s, key); ok {
		return v, nil
	}
	v, err := headlineNightVerdictSQL(ctx, s.pool, series)
	if err == nil {
		gridEvalMemoPut(ctx, s, key, v)
	}
	return v, err
}

func headlineNightVerdictWith(ctx context.Context, q headlineQuerier, query string, series health.HeadlineNightSeries) (headlineVerdict, error) {
	hr, err := json.Marshal(series.NightHR)
	if err != nil {
		return headlineVerdict{}, err
	}
	hrv, err := json.Marshal(series.NightHRV)
	if err != nil {
		return headlineVerdict{}, err
	}
	return scanHeadlineVerdict(q.QueryRow(ctx, query, series.Date, json.RawMessage(hr), json.RawMessage(hrv), series.Sleep, series.Awake))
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

// headlineSQL is the live headline, localised from ls: headline_v3 on the night series of d when d is a
// night-window input (readiness formula 5), headline_v1 on the calendar-aligned day series otherwise.
// A nil result means no headline.
func (s *DB) headlineSQL(ctx context.Context, d health.RawMetrics, ls health.LangStrings) (*health.HeadlineSignal, error) {
	var v headlineVerdict
	var err error
	if d.NightWindow {
		in := health.HeadlineNightInputs(d)
		if v, err = headlineNightVerdictSQL(ctx, s.pool, in); err == nil {
			v, err = s.headlineAgainstUsual(ctx, v, in)
		}
	} else {
		v, err = headlineVerdictSQL(ctx, s.pool, health.HeadlineSeriesInputs(d))
	}
	if err != nil || v.Key == "" {
		return nil, err
	}
	return health.HeadlineFromVerdict(v.Key, v.Severity, v.Deviation, v.Metrics, ls), nil
}
