package storage

import (
	"testing"

	"health-receiver/internal/health"
)

// Each read reports "dbt" only when a published decision or dbt step
// publication answered it, and "go" when the flag is off or the publication
// does not match the live inputs.
func TestResponseProvenanceFollowsPublishedDecisions(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	const date = "2026-03-31"
	id := insertTestRawRecord(t, db, "response-provenance-fixture")
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points(health_record_id,metric_name,units,date,qty,source,quality)
 SELECT $1,v.metric,v.units,to_char('2026-03-31'::date-n,'YYYY-MM-DD')||' 07:00:00 +0000',v.qty,'Synthetic Watch','ok'
 FROM generate_series(0,14) n CROSS JOIN LATERAL (VALUES
 ('heart_rate_variability','ms',(50+n%5)::float8),('resting_heart_rate','bpm',(60+n%4)::float8),('sleep_total','hr',(7+(n%3)*0.25)::float8)
 ) v(metric,units,qty)`, id); err != nil {
		t.Fatal(err)
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}

	// Readiness history and the morning briefing projection share one receipt set.
	exec("update hdbt_state set shadow_enabled=true")
	exec("insert into settings(key,value) values($1,'true') on conflict(key) do update set value=excluded.value", SettingDecisionCapture)
	history, source, err := unit.computeReadinessHistoryAtSource(ctx, 1, date)
	if err != nil || len(history) != 1 || source != ProvenanceGo {
		t.Fatalf("history before receipts: pts=%v source=%q err=%v", history, source, err)
	}
	raw := &health.RawMetrics{LastDate: date}
	if _, source, err = unit.morningReadinessProjectionSource(ctx, raw); err != nil || source != ProvenanceGo {
		t.Fatalf("morning before receipts: source=%q err=%v", source, err)
	}
	exec("insert into hdbt_decision_results(metric,decision_key,input_hash,formula_version,result) select metric,decision_key,input_hash,formula_version,result from hdbt_decision_inputs where metric='readiness'")
	exec("insert into settings(key,value) values($1,'false') on conflict(key) do update set value=excluded.value", SettingDecisionResultReads)
	if _, source, err = unit.computeReadinessHistoryAtSource(ctx, 1, date); err != nil || source != ProvenanceGo {
		t.Fatalf("history with reads disabled: source=%q err=%v", source, err)
	}
	exec("insert into settings(key,value) values($1,'true') on conflict(key) do update set value=excluded.value", SettingDecisionResultReads)
	published, source, err := unit.computeReadinessHistoryAtSource(ctx, 1, date)
	if err != nil || source != ProvenanceDBT || len(published) != 1 || published[0].Score != history[0].Score {
		t.Fatalf("history with published receipts: pts=%v source=%q err=%v", published, source, err)
	}
	if _, source, err = unit.morningReadinessProjectionSource(ctx, raw); err != nil || source != ProvenanceDBT {
		t.Fatalf("morning with published receipts: source=%q err=%v", source, err)
	}
	// A changed live input no longer matches its receipt, so the Go evaluator answers.
	changed := morningReadinessInput(raw)
	changed.Sleep = []float64{5}
	if _, source, err = unit.readReadinessScoresSource(ctx, "morning", []readinessScoreInput{changed}); err != nil || source != ProvenanceGo {
		t.Fatalf("changed input: source=%q err=%v", source, err)
	}

	// Daily steps: the dbt publication answers only while read_enabled is set.
	state := emptyCacheMaintenanceState()
	state.CompletedIdentity = CacheMaintenanceIdentity()
	if _, err := lockCacheMaintenanceRow(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := saveCacheMaintenanceRow(ctx, tx, state); err != nil {
		t.Fatal(err)
	}
	exec("update hdbt_state set initialized=true,ready=true,read_enabled=true,source_generation=0,formula_id=$1", hdbtFormula)
	exec("insert into hdbt_daily_metrics(date,steps) values('2026-10-10',72)")
	exec("insert into daily_scores(date,steps) values('2026-10-07',19),('2026-10-10',null)")
	points, source, err := unit.dailyStepSeriesTxSource(ctx, tx, "", "2026-10-10")
	if err != nil || source != ProvenanceDBT || len(points) != 1 || points[0] != (DailyStepPoint{"2026-10-10", 72}) {
		t.Fatalf("steps with published publication: pts=%+v source=%q err=%v", points, source, err)
	}
	exec("update hdbt_state set read_enabled=false")
	points, source, err = unit.dailyStepSeriesTxSource(ctx, tx, "", "2026-10-10")
	if err != nil || source != ProvenanceGo || len(points) != 1 || points[0] != (DailyStepPoint{"2026-10-07", 19}) {
		t.Fatalf("steps with reads disabled: pts=%+v source=%q err=%v", points, source, err)
	}
}
