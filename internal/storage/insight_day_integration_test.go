package storage

import (
	"testing"

	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

func TestInsightDayReceiptAndExactReader(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := unit.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(hdbtDDL)
	exec(decisionJournalDDL)
	exec(`update hdbt_state set shadow_enabled=true;
 insert into settings(key,value) values('dbt_decision_capture_v1','true'),('dbt_decision_result_reads_v1','true') on conflict(key) do update set value='true'`)

	briefing := func(readiness int) *health.BriefingResponse {
		return &health.BriefingResponse{Date: unit.Today(), ReadinessToday: readiness, DailyDecision: &health.DailyDecision{ID: "d", Mode: "moderate"}}
	}
	count := func() int {
		var n int
		if err := unit.pool.QueryRow(ctx, `select count(*) from hdbt_decision_inputs where metric='insight_day'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	publish := func(hash string) {
		exec(`insert into hdbt_decision_results select metric,decision_key,input_hash,formula_version,
 jsonb_build_object('schema','insight_day/1','policy_rev','p','verdict',jsonb_build_object('state','ready','mode','moderate'),'findings','[]'::jsonb,'lines','[]'::jsonb,'monitor','[]'::jsonb,'domains','[]'::jsonb)
 from hdbt_decision_inputs where metric='insight_day' and input_hash=$1`, hash)
	}

	a, err := unit.InsightDay(ctx, briefing(65))
	if err != nil {
		t.Fatal(err)
	}
	if a.Source != insight.SourceFallback || !a.Writable || a.InputHash == "" || count() != 1 {
		t.Fatalf("first read: %+v receipts=%d", a, count())
	}
	again, _ := unit.InsightDay(ctx, briefing(65))
	if again.InputHash != a.InputHash || count() != 1 {
		t.Fatalf("same inputs must not write a second receipt: %d", count())
	}
	publish(a.InputHash)
	exact, err := unit.InsightDay(ctx, briefing(65))
	if err != nil || exact.Source != insight.SourceExact || exact.Result == nil {
		t.Fatalf("published hash must read exact: %+v %v", exact, err)
	}
	// B has no result yet: the exact reader never returns A's result for B.
	b, _ := unit.InsightDay(ctx, briefing(40))
	if b.InputHash == a.InputHash || b.Source != insight.SourceFallback || count() != 2 {
		t.Fatalf("changed inputs: %+v receipts=%d", b, count())
	}
	// A again: the old publication is reused, nothing is recomputed or written.
	back, _ := unit.InsightDay(ctx, briefing(65))
	if back.Source != insight.SourceExact || back.InputHash != a.InputHash || count() != 2 {
		t.Fatalf("A->B->A must read A exactly: %+v", back)
	}
	// A quarantined receipt reads as missing.
	exec(`update hdbt_decision_queue set blocked_reason='result_conflict' where metric='insight_day'`)
	blocked, _ := unit.InsightDay(ctx, briefing(65))
	if blocked.Source != insight.SourceFallback {
		t.Fatalf("blocked receipt must not be served: %+v", blocked)
	}
}
