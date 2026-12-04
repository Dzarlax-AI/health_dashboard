package storage

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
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

// A request-time repair recomputes dirty dates, so it is never reported as "dbt".
func TestStepProvenanceRepairBranchReportsGo(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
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
	state := emptyCacheMaintenanceState()
	state.CompletedIdentity = CacheMaintenanceIdentity()
	if _, err := lockCacheMaintenanceRow(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := saveCacheMaintenanceRow(ctx, tx, state); err != nil {
		t.Fatal(err)
	}
	exec("update hdbt_state set shadow_enabled=true")
	exec("update hdbt_state set initialized=true,ready=true,read_enabled=true,source_generation=0,formula_id=$1", hdbtFormula)
	exec("insert into hdbt_daily_metrics(date,steps) values('2026-10-03',50),('2026-10-10',72)")
	exec("insert into daily_scores(date,steps) values('2026-10-03',1),('2026-10-10',2)")

	// Clean publication with no dirty dates.
	points, source, err := unit.dailyStepSeriesTxSource(ctx, tx, "2026-10-01", "2026-10-05")
	if err != nil || source != ProvenanceDBT || len(points) != 1 || points[0] != (DailyStepPoint{"2026-10-03", 50}) {
		t.Fatalf("clean range: pts=%+v source=%q err=%v", points, source, err)
	}
	// A dirty date outside the range does not force a repair inside it.
	exec("insert into hdbt_dirty(date,generation) values('2026-10-20',0)")
	points, source, err = unit.dailyStepSeriesTxSource(ctx, tx, "2026-10-01", "2026-10-05")
	if err != nil || source != ProvenanceDBT || len(points) != 1 {
		t.Fatalf("clean range with dirty dates elsewhere: pts=%+v source=%q err=%v", points, source, err)
	}
	// Mixed: published rows plus a dirty date inside the range, recomputed at request time.
	exec("insert into hdbt_dirty(date,generation) values('2026-10-10',0)")
	_, source, err = unit.dailyStepSeriesTxSource(ctx, tx, "2026-10-03", "2026-10-10")
	if err != nil || source != ProvenanceGo {
		t.Fatalf("mixed range: source=%q err=%v", source, err)
	}
	// Dirty-only: the requested day itself is recomputed.
	_, source, err = unit.dailyStepSeriesTxSource(ctx, tx, "2026-10-20", "2026-10-20")
	if err != nil || source != ProvenanceGo {
		t.Fatalf("dirty-only range: source=%q err=%v", source, err)
	}
	// The canonical metric path needs a real pool (it opens a RepeatableRead
	// transaction), so commit this disposable setup and read through the pool.
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	_, source, err = db.MetricQuantitiesForContractWithProvenance(ctx, "step_count", "2026-10-01", "2026-10-05", "day", "SUM", false)
	if err != nil || source != ProvenanceDBT {
		t.Fatalf("canonical clean range: source=%q err=%v", source, err)
	}
}

// One receipt leaves the batch on the Go evaluator. Both receipts answer it
// from the publication with the same scores and order.
func TestReadinessHistoryTwoDateProvenance(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	const date = "2026-03-31"
	id := insertTestRawRecord(t, db, "two-date-provenance-fixture")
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
	exec("update hdbt_state set shadow_enabled=true")
	exec("insert into settings(key,value) values($1,'true') on conflict(key) do update set value=excluded.value", SettingDecisionCapture)
	base, source, err := unit.computeReadinessHistoryAtSource(ctx, 2, date)
	if err != nil || len(base) != 2 || base[0].Date != "2026-03-30" || base[1].Date != date || source != ProvenanceGo {
		t.Fatalf("baseline: pts=%v source=%q err=%v", base, source, err)
	}
	exec("insert into settings(key,value) values($1,'true') on conflict(key) do update set value=excluded.value", SettingDecisionResultReads)
	exec("insert into hdbt_decision_results(metric,decision_key,input_hash,formula_version,result) select metric,decision_key,input_hash,formula_version,result from hdbt_decision_inputs where metric='readiness' and decision_key='history/2026-03-30'")
	one, source, err := unit.computeReadinessHistoryAtSource(ctx, 2, date)
	if err != nil || source != ProvenanceGo || !sameReadinessScores(one, base) {
		t.Fatalf("one receipt: pts=%v source=%q err=%v", one, source, err)
	}
	exec("insert into hdbt_decision_results(metric,decision_key,input_hash,formula_version,result) select metric,decision_key,input_hash,formula_version,result from hdbt_decision_inputs where metric='readiness' and decision_key='history/" + date + "'")
	both, source, err := unit.computeReadinessHistoryAtSource(ctx, 2, date)
	if err != nil || source != ProvenanceDBT || !sameReadinessScores(both, base) {
		t.Fatalf("both receipts: pts=%v source=%q err=%v", both, source, err)
	}
}

func sameReadinessScores(a, b []health.ReadinessPoint) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Date != b[i].Date || a[i].Score != b[i].Score {
			return false
		}
	}
	return true
}

// The final briefing JSON carries readiness_provenance only for a published
// projection that Go left unchanged, and never a generic "provenance" key.
func TestBriefingReadinessProvenanceFinalJSON(t *testing.T) {
	projection := health.ReadinessProjection{RawScore: 78, DisplayScore: 78, Confidence: "final"}
	marshal := func(resp *health.BriefingResponse) string {
		t.Helper()
		b, err := json.Marshal(resp)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	matching := &health.BriefingResponse{ReadinessRawScore: 78, ReadinessDisplayScore: 78, ReadinessConfidence: "final"}
	matching.ReadinessProvenance = briefingReadinessProvenance(ProvenanceDBT, projection, matching)
	if got := marshal(matching); !strings.Contains(got, `"readiness_provenance":"dbt"`) || strings.Contains(got, `"provenance":`) {
		t.Fatalf("matching receipt JSON: %s", got)
	}

	capped := &health.BriefingResponse{ReadinessRawScore: 78, ReadinessDisplayScore: 65, ReadinessConfidence: "provisional", ReadinessCapReason: "stress_headline"}
	capped.ReadinessProvenance = briefingReadinessProvenance(ProvenanceDBT, projection, capped)
	if got := marshal(capped); !strings.Contains(got, `"readiness_provenance":"go"`) {
		t.Fatalf("Go-applied cap must report go: %s", got)
	}

}

// A sleep-rollout briefing must omit readiness_provenance even though the shared
// builder would report a published readiness projection for the same day.
func TestRolloutBriefingOmitsReadinessProvenance(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	const date = "2026-03-31"
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_EARLY_OBSERVATIONS_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "")
	if err := db.EnsureTenantIdentity(ctx, uuid.New(), uuid.New()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores(date,hrv_avg,rhr_avg,sleep_total)
		SELECT ($1::date-i)::text,42+i%3,60+i%4,7.5 FROM generate_series(0,29) i`, date); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source) VALUES('step_count',$1,'fixture')`, date+" 07:00:00"); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(sleepGoProjection{From: date, Through: date, Sources: []string{"watch", "ring"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSettings(map[string]string{SleepRolloutModeSetting: "prepare", SleepGoProjectionSetting: string(raw), SettingDecisionCapture: "true"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, "update hdbt_state set shadow_enabled=true"); err != nil {
		t.Fatal(err)
	}
	plain := &DB{pool: db.pool}
	rollout := &DB{pool: db.pool, sleepRolloutTenant: true}

	// The first build journals the readiness inputs; matching receipts then publish them.
	if _, err := plain.GetHealthBriefing("en"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, "insert into hdbt_decision_results(metric,decision_key,input_hash,formula_version,result) select metric,decision_key,input_hash,formula_version,result from hdbt_decision_inputs where metric='readiness'"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSettings(map[string]string{SettingDecisionResultReads: "true"}); err != nil {
		t.Fatal(err)
	}
	published, err := plain.GetHealthBriefing("en")
	if err != nil {
		t.Fatal(err)
	}
	if published.ReadinessProvenance != ProvenanceDBT {
		t.Fatalf("fixture must publish the shared readiness projection, got %q", published.ReadinessProvenance)
	}

	response, handled, err := rollout.sleepRolloutBriefing("en", false)
	if err != nil || !handled || response == nil {
		t.Fatalf("rollout did not handle the briefing: handled=%v err=%v", handled, err)
	}
	if response.ReadinessScore == 0 {
		t.Fatal("rollout briefing has no readiness score")
	}
	body, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), `"readiness_provenance"`) {
		t.Fatalf("rollout briefing must omit readiness_provenance: %s", body)
	}
}
