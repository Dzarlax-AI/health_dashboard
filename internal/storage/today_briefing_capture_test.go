package storage

import (
	"math"
	"os"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

func TestInstalledBriefingSeriesReplay(t *testing.T) {
	graph := os.Getenv("PROFILE_GRAPH_SCHEMA")
	if graph == "" || os.Getenv("HEALTH_PROFILE_GRAPH_PROBE") != "1" {
		t.Skip("requires isolated briefing graph")
	}
	ctx := t.Context()
	db, err := NewWithSchema(ctx, os.Getenv("DATABASE_URL"), os.Getenv("PROFILE_SOURCE_SCHEMA"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	g := func(name string) string { return pgx.Identifier{graph, name}.Sanitize() }
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("insert into settings(key,value) values($1,'true') on conflict(key) do update set value=excluded.value", SettingDecisionCapture)
	d := health.RawMetrics{LastDate: "2026-01-18", Steps: []float64{75, 50, 50}, RHR: []float64{50, 60}, HRV: []float64{45, 35}, Resp: []float64{16, 14},
		Sleep: []float64{8, 6, 8, 6, 8, 6, 8, 99}, NightSleep: []float64{7, 6}, Deep: []float64{1.25, 1}, REM: []float64{1.5}, Awake: []float64{0.5}}
	trends, weekly, _, _, err := unit.briefingMetrics(ctx, &d, "")
	if err != nil {
		t.Fatal(err)
	}
	b := &health.BriefingResponse{Date: d.LastDate, RawMetrics: &d}
	if _, err := unit.liveDailyDecision(ctx, d.LastDate, b); err != nil {
		t.Fatal(err)
	}
	var key string
	if err := tx.QueryRow(ctx, "select 'briefing:'||input_hash from hdbt_decision_inputs where metric='today_briefing' and decision_key=$1 order by captured_at desc limit 1", d.LastDate).Scan(&key); err != nil {
		t.Fatal(err)
	}
	var got health.SleepAnalysis
	if err := tx.QueryRow(ctx, "select weekly_sleep from "+g("weekly_sleep_analysis_v1")+" where profile=current_user and capture=to_jsonb($1::text)", key).Scan(&got); err != nil || !reflect.DeepEqual(weekly, &got) {
		t.Fatalf("weekly sleep: %v, got %+v want %+v", err, got, weekly)
	}
	var actual map[string]health.MetricTrend
	if err := tx.QueryRow(ctx, `select jsonb_object_agg(metric,jsonb_build_object('Pct7',pct7,'Pct30',pct30,'Status7',status7,'Status30',status30,
		'Has7',coalesce(baseline7<>0,false),'Has30',coalesce(baseline30<>0,false))) from `+g("briefing_metric_trends_v1")+` where profile=current_user and capture=to_jsonb($1::text)`, key).Scan(&actual); err != nil || len(actual) != 5 || !reflect.DeepEqual(actual, trends) {
		t.Fatalf("card trends: %v, got %+v want %+v", err, actual, trends)
	}
	exec("insert into daily_scores(date) values($1) on conflict do nothing", d.LastDate)
	v := 2.
	i := &stressSignalInputs{hourZ: []float64{2.5, 1.5, 1.5, 1.5, math.NaN()}, threshold: 1, temp: &v, resp: &v, drop: &v, rhr: &v, dayHR: &v}
	res := SustainedHRLoadResult{signalInputs: i}
	if err := tx.QueryRow(ctx, dbtmetrics.BriefingStressSignalsSQL(), i.hourZ, i.threshold, i.temp, i.resp, i.drop, i.rhr, i.dayHR).Scan(&res.SustainedHRLoadZ, &res.Flags); err != nil {
		t.Fatal(err)
	}
	if res.SustainedHRLoadZ != 3 || !reflect.DeepEqual(res.Flags, []string{"acute_stress", "sustained_load", "illness_signature", "recovery_debt"}) {
		t.Fatalf("live stress: %+v", res)
	}
	if err := unit.writeSustainedHRLoadRowContext(ctx, d.LastDate, res); err != nil {
		t.Fatal(err)
	}
	var match bool
	if err := tx.QueryRow(ctx, `select s.load=(j.result->>'load')::float8 and s.acute and s.sustained and s.illness_signature and s.recovery_debt and not s.rebound and s.walking_reason is null and s.correlation is null
		from hdbt_decision_inputs j join `+g("briefing_signals_v1")+` s on s.profile=current_user and s.capture=to_jsonb('stress:'||j.decision_key||':'||j.input_hash)
		where j.metric='stress_signals' and j.decision_key=$1`, d.LastDate).Scan(&match); err != nil || !match {
		t.Fatalf("stress signal parity: %v, match %v", err, match)
	}
	exec("insert into hdbt_decision_inputs values('today_briefing','2026-01-17','old',now(),3,'{}','{}')")
	for _, model := range []string{"weekly_sleep_analysis_v1", "briefing_metric_trends_v1", "briefing_signals_v1"} {
		if err := tx.QueryRow(ctx, "select not exists(select from "+g(model)+" where profile=current_user and capture=to_jsonb('briefing:old'::text))").Scan(&match); err != nil || !match {
			t.Fatalf("old receipt produced %s: %v", model, err)
		}
	}
}
