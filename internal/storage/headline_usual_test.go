package storage

import (
	"context"
	"encoding/json"
	"math"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// The headline names the usual value every other reader shows: a deviation from the verdict's own mean that
// is no deviation from it is not told, and the next candidate takes its place.
func TestHeadlineIsToldAgainstTheOneUsual(t *testing.T) {
	pool := macroParityPool(t)
	query := "select coalesce(key,''),coalesce(severity,''),coalesce(metrics,'[]'::jsonb),coalesce(deviation,''),steps from (" + dbtmetrics.HeadlineUsualSQL(
		"(select $1::text as key,'info'::text as severity,$2::jsonb as metrics,'below_baseline'::text as deviation,$3::jsonb as steps)",
		"(select key as metric,value::float8 as value from jsonb_each_text($4::jsonb))") + ") h"
	type m = map[string]any
	sleep := m{"metric": "sleep_total", "value": 6.4, "baseline": 7.5, "z_score": -1.6, "min_abs": 0.5, "plausible": true, "meaningful": true}
	pulse := m{"metric": "night_heart_rate", "value": 60.0, "baseline": 55.0, "z_score": 1.2, "min_abs": 3, "plausible": true, "meaningful": true}
	for _, c := range []struct {
		name, key            string
		cands                []m
		usual                m
		wantKey, wantMetric  string
		wantUsual, wantDelta float64
		wantSeverity         string
	}{
		{"told with the shared value", "single_deviation", []m{sleep, pulse}, m{"sleep_total": 7.0, "night_heart_rate": 54}, "single_deviation", "sleep_total", 7, -0.6, "warning"},
		{"too small against it: the next one", "single_deviation", []m{sleep, pulse}, m{"sleep_total": 6.6, "night_heart_rate": 54}, "single_deviation", "night_heart_rate", 54, 6, "info"},
		{"to the other side: nothing stands out", "single_deviation", []m{sleep}, m{"sleep_total": 5.8}, "stable", "", 0, 0, "info"},
		{"no usual value yet: no headline", "single_deviation", []m{sleep}, m{}, "", "", 0, 0, ""},
		{"sleep debt keeps its decision", "sleep_debt", []m{sleep}, m{"sleep_total": 7.0}, "sleep_debt", "sleep_total", 7, -0.6, "info"},
		{"sleep debt without a usual value", "sleep_debt", []m{sleep}, m{}, "sleep_debt", "sleep_total", 0, 0, "info"},
	} {
		metrics, _ := json.Marshal(c.cands[:1])
		steps, _ := json.Marshal(m{"deviation": m{"candidates": c.cands}})
		usual, _ := json.Marshal(c.usual)
		v, err := scanHeadlineVerdict(pool.QueryRow(context.Background(), query, c.key, json.RawMessage(metrics), json.RawMessage(steps), json.RawMessage(usual)))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if v.Key != c.wantKey || v.Severity != c.wantSeverity || (c.wantMetric == "") != (len(v.Metrics) == 0) {
			t.Errorf("%s: %+v", c.name, v)
			continue
		}
		if c.wantMetric != "" && (v.Metrics[0].Metric != c.wantMetric || v.Metrics[0].Baseline != c.wantUsual || math.Abs(v.Metrics[0].DeltaAbs-c.wantDelta) > 1e-9) {
			t.Errorf("%s: %+v", c.name, v.Metrics[0])
		}
	}
}
