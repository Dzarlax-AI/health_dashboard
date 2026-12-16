package storage

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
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
	exec(`update hdbt_state set shadow_enabled=true`)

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
 jsonb_build_object('schema','insight_day/'||formula_version,'policy_rev','p','verdict',jsonb_build_object('state','ready','mode','moderate'),'findings','[]'::jsonb,'lines','[]'::jsonb,'monitor','[]'::jsonb,'domains','[]'::jsonb)
 || case when formula_version>=3 then jsonb_build_object('presentation','`+completePresentationJSON+`'::jsonb) else '{}'::jsonb end
 from hdbt_decision_inputs where metric='insight_day' and input_hash=$1`, hash)
	}

	a, err := unit.InsightDay(ctx, briefing(65))
	if err != nil {
		t.Fatal(err)
	}
	if a.Source != insight.SourceFallback || !a.Writable || a.DesiredHash == "" || a.InputHash != "" || count() != 1 {
		t.Fatalf("first read: %+v receipts=%d", a, count())
	}
	again, _ := unit.InsightDay(ctx, briefing(65))
	if again.DesiredHash != a.DesiredHash || count() != 1 {
		t.Fatalf("same inputs must not write a second receipt: %d", count())
	}
	publish(a.DesiredHash)
	exact, err := unit.InsightDay(ctx, briefing(65))
	if err != nil || exact.Source != insight.SourceExact || exact.Result == nil {
		t.Fatalf("published hash must read exact: %+v %v", exact, err)
	}
	// B has no result yet: the exact reader never returns A's result for B; A's published result stands in
	// for display only (source published, A's own hash), never delivered and never fresh.
	b, _ := unit.InsightDay(ctx, briefing(40))
	if b.DesiredHash == a.DesiredHash || b.Source != insight.SourcePublished || b.InputHash != a.DesiredHash || count() != 2 {
		t.Fatalf("changed inputs: %+v receipts=%d", b, count())
	}
	if b.Fresh() || b.Delivery() != nil {
		t.Fatalf("a published stand-in must not be fresh or delivered: %+v", b)
	}
	// A again: the old publication is reused, nothing is recomputed or written.
	back, _ := unit.InsightDay(ctx, briefing(65))
	if back.Source != insight.SourceExact || back.InputHash != a.DesiredHash || count() != 2 {
		t.Fatalf("A->B->A must read A exactly: %+v", back)
	}
	// A quarantined receipt reads as missing.
	exec(`update hdbt_decision_queue set blocked_reason='result_conflict' where metric='insight_day'`)
	blocked, _ := unit.InsightDay(ctx, briefing(65))
	if blocked.Source != insight.SourceFallback {
		t.Fatalf("blocked receipt must not be served: %+v", blocked)
	}
	// An unenrolled worker cannot publish: the receipt is still captured, but
	// nothing waits for its result.
	exec(`update hdbt_state set shadow_enabled=false`)
	before := count()
	unenrolled, err := unit.InsightDay(ctx, briefing(30))
	if err != nil || unenrolled.Writable || unenrolled.DesiredHash == "" || count() != before+1 {
		t.Fatalf("unenrolled profile must capture without awaiting: %+v receipts=%d err=%v", unenrolled, count(), err)
	}
}

func TestInsightDayDeliveredStandsInWithItsOwnHash(t *testing.T) {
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
	exec(`update hdbt_state set shadow_enabled=true`)
	briefing := func(readiness int) *health.BriefingResponse {
		return &health.BriefingResponse{Date: unit.Today(), ReadinessToday: readiness, DailyDecision: &health.DailyDecision{ID: "d", Mode: "moderate"}}
	}
	a, err := unit.InsightDay(ctx, briefing(65))
	if err != nil {
		t.Fatal(err)
	}
	policy := a.PolicyRev
	exec(`insert into hdbt_decision_results select metric,decision_key,input_hash,formula_version,
 jsonb_build_object('schema','insight_day/'||formula_version,'policy_rev',$2::text,'verdict',jsonb_build_object('state','ready','mode','moderate'),'findings','[]'::jsonb,'lines','[]'::jsonb,'monitor','[]'::jsonb,'domains','[]'::jsonb)
 || case when formula_version>=3 then jsonb_build_object('presentation','`+completePresentationJSON+`'::jsonb) else '{}'::jsonb end
 from hdbt_decision_inputs where metric='insight_day' and input_hash=$1`, a.DesiredHash, policy)
	// A delivered morning report that recorded revision A.
	delivery := (&InsightDayRevision{Date: a.Date, InputHash: a.DesiredHash, PolicyRev: policy, Source: insight.SourceExact,
		Result: &insight.Result{Verdict: insight.ResultVerdict{Mode: "moderate"}}}).Delivery()
	ctxJSON, _ := json.Marshal(map[string]any{"insight": delivery})
	exec(`insert into report_history (id, delivery_key, revision, kind, format_revision, local_date, timezone, language, prepared_at, is_preview, plain_body, decision_id, context, ai_metadata, fallback_reason)
 values (gen_random_uuid(), 'report:morning:'||$1::text, 1, 'morning', 'v1', $1, 'UTC', 'en', now(), false, 'x', 'd', $2::jsonb, '{}', '')`, a.Date, string(ctxJSON))
	exec(`insert into report_delivery_attempts(id,report_id,format,body,status,reserved_at,error_code)
 select gen_random_uuid(), id, 'html', 'x', 'sent', now(), '' from report_history`)

	// The inputs change (B): its result is pending, A stands in under its own hash.
	b, err := unit.InsightDay(ctx, briefing(40))
	if err != nil {
		t.Fatal(err)
	}
	if b.Source != insight.SourceDelivered || b.InputHash != a.DesiredHash || b.DesiredHash == a.DesiredHash {
		t.Fatalf("delivered stand-in must show A's hash and track B as desired: %+v", b)
	}
	if d := b.Delivery(); d == nil || d.InputHash != a.DesiredHash {
		t.Fatalf("delivery record must carry the displayed hash: %+v", d)
	}
}

// probeFailPool fails only the decision capture probe.
type probeFailPool struct{ storagePool }

type probeFailedRow struct{ err error }

func (r probeFailedRow) Scan(...any) error { return r.err }

func (p probeFailPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if sql == decisionCaptureProbeSQL {
		return probeFailedRow{errors.New("synthetic probe failure")}
	}
	return p.storagePool.QueryRow(ctx, sql, args...)
}

func TestInsightCaptureProbeErrorIsAnError(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	unit := &DB{pool: probeFailPool{storagePool: db.pool}}
	in := &insight.Inputs{Date: "2026-06-15", PolicyRev: "p", IllnessConfidence: "none"}
	if _, enabled, _, err := unit.recordInsightReceipt(ctx, in); err == nil || enabled {
		t.Fatalf("a failed capture probe must be returned, got enabled=%v err=%v", enabled, err)
	}
}

// legacyUpdateReason is the update reason of a revision whose result and
// delivered revision predate /3: the declared rules over facts taken from the
// receipts.
func legacyUpdateReason(prev, cur *insight.Inputs, res *insight.Result, delivered *InsightDelivery) string {
	return insight.UpdateReason(res, cur, insight.UpdateFactsFromInputs(prev), delivered.FindingKeys)
}

func TestDeriveUpdateReasonComparesSleepAtReceiptPrecision(t *testing.T) {
	mk := func(v float64) *insight.Inputs {
		return &insight.Inputs{Date: "2026-06-15", Series: map[string][]insight.Point{"sleep_duration": {{Date: "2026-06-15", Value: v}}}}
	}
	res := &insight.Result{}
	if got := legacyUpdateReason(mk(7.5), mk(7.5000004), res, &InsightDelivery{}); got == "sleep_corrected" {
		t.Fatalf("a difference below receipt precision is not a correction: %s", got)
	}
	if got := legacyUpdateReason(mk(7.5), mk(7.25), res, &InsightDelivery{}); got != "sleep_corrected" {
		t.Fatalf("a real correction is reported: %s", got)
	}
	// A delivery made before the night arrived (no sleep for the day) reads
	// "sleep counted" once the night is in.
	noNight := &insight.Inputs{Date: "2026-06-15", Series: map[string][]insight.Point{"sleep_duration": {{Date: "2026-06-14", Value: 7}}}}
	if got := legacyUpdateReason(noNight, mk(7.25), res, &InsightDelivery{}); got != "sleep_corrected" {
		t.Fatalf("an arrived night is reported as sleep: %s", got)
	}
}

// completePresentationJSON is a complete insight_day/3 presentation block.
const completePresentationJSON = `{"day_parts":{"morning_until_hour":12,"day_until_hour":19},"stand_in":{"same_mode_only":true,"drop_kinds":[],"drop_on_readiness_mismatch":true,"drop_modes":[]},
 "preliminary":{"cap_modes":{},"mode":null,"action_id":null},"night":{"default_wake_min":420,"bedtime_min":null,"past_from_min":null},
 "update":{"rules":[],"fallback":"other","facts":{"sleep_today_milli":null,"readiness":null}}}`

func withPresentation(version int) string {
	if version >= 3 {
		return `,"presentation":` + completePresentationJSON
	}
	return ""
}

func TestInsightDayHashCoversFormulaVersionAndReaderAcceptsBoth(t *testing.T) {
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
	exec(`update hdbt_state set shadow_enabled=true`)
	hash := func(version int) string {
		var h string
		if err := unit.pool.QueryRow(ctx, insightHashSQL, json.RawMessage(`{"a":1}`), version).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	// version 1 keeps the pre-v30 identity: sha256 of [1,<inputs>]
	var legacy string
	if err := unit.pool.QueryRow(ctx, `select encode(sha256(convert_to(jsonb_build_array(1,'{"a":1}'::jsonb)::text,'UTF8')),'hex')`).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if hash(1) != legacy || hash(1) == hash(2) {
		t.Fatalf("hash must keep the /1 identity and differ by version: %s %s %s", legacy, hash(1), hash(2))
	}
	for v := 1; v <= 9; v++ {
		h := hash(v)
		exec(`insert into hdbt_decision_inputs(metric,decision_key,input_hash,captured_at,formula_version,inputs,result)
 values ('insight_day','2026-01-01',$1,now(),$2,'{}','{"authority":"dbt"}')`, h, v)
		exec(`insert into hdbt_decision_results(metric,decision_key,input_hash,formula_version,result)
 values ('insight_day','2026-01-01',$1,$2,$3::jsonb)`, h, v, `{"schema":"insight_day/`+string(rune('0'+v))+`","policy_rev":"p"`+withPresentation(v)+`}`)
	}
	for v, want := range map[int]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true, 7: true, 8: true, 9: false} {
		res, _, err := unit.readInsightResult(ctx, "2026-01-01", hash(v))
		if err != nil || (res != nil) != want || (want && res.Version != v) {
			t.Fatalf("version %d: result %+v err %v, want found=%v", v, res, err, want)
		}
	}
	// a /3 row whose presentation block is incomplete reads as missing (the fallback verdict), not as an error
	exec(`update hdbt_decision_results set result='{"schema":"insight_day/3","policy_rev":"p","presentation":{"day_parts":{},"stand_in":{}}}' where input_hash=$1`, hash(3))
	if res, _, err := unit.readInsightResult(ctx, "2026-01-01", hash(3)); err != nil || res != nil {
		t.Fatalf("an incomplete presentation block must read as missing: %+v %v", res, err)
	}
	// a /2 row whose result names /1 reads as missing
	exec(`update hdbt_decision_results set result='{"schema":"insight_day/1","policy_rev":"p"}' where input_hash=$1`, hash(2))
	if res, _, err := unit.readInsightResult(ctx, "2026-01-01", hash(2)); err != nil || res != nil {
		t.Fatalf("schema/version mismatch must read as missing: %+v %v", res, err)
	}
}

// A published insight_day/3 or later result (the backend writes /4) carries the
// sleep need dbt computed and the presentation block; the reader hands them over
// unchanged and the evening fields follow from them.
func TestInsightDayReadsPublishedSleepNeedAndPresentationV3(t *testing.T) {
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
	exec(`update hdbt_state set shadow_enabled=true`)

	b := &health.BriefingResponse{Date: unit.Today(), ReadinessToday: 65, DailyDecision: &health.DailyDecision{ID: "d", Mode: "moderate"}}
	a, err := unit.InsightDay(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	fixture := `{"schema":"` + insight.SchemaFor(insight.WriteFormulaVersion) + `","policy_rev":"p","verdict":{"state":"ready","mode":"moderate"},
 "findings":[],"lines":[],"monitor":[],"domains":[],"omitted":[],"all_usual":true,"evening":null,
 "sleep_need":{"hours":7.5,"basis":"usual","n":14,"window":{"from":"2026-11-20","to":"2026-12-04"}},
 "typical_wake_min":420,
 "presentation":{"day_parts":{"morning_until_hour":12,"day_until_hour":19},"stand_in":{"same_mode_only":true,"drop_kinds":["trend_positive"],"drop_on_readiness_mismatch":true,"drop_modes":["rest"]},
  "preliminary":{"cap_modes":{"push_hard":"moderate"},"mode":"moderate","action_id":"moderate_activity"},"night":{"default_wake_min":420,"bedtime_min":1365,"past_from_min":0},
  "update":{"rules":[{"reason":"recovery_changed","test":"fact_changed","key":"readiness","null_changes":false}],"fallback":"other","facts":{"sleep_today_milli":null,"readiness":65}}}}`
	exec(`insert into hdbt_decision_results(metric,decision_key,input_hash,formula_version,result)
 select metric,decision_key,input_hash,formula_version,$2::jsonb from hdbt_decision_inputs where metric='insight_day' and input_hash=$1`, a.DesiredHash, fixture)
	if n, err := unit.PublishedSleepNeed(ctx, b); err != nil || n == nil || n.Hours == nil || *n.Hours != 7.5 {
		t.Fatalf("exact sleep need: %v %v", n, err)
	}

	exact, err := unit.InsightDay(ctx, b)
	if err != nil || exact.Source != insight.SourceExact || exact.Result == nil {
		t.Fatalf("published result must read exact: %+v %v", exact, err)
	}
	need := exact.Result.SleepNeed
	if need == nil || need.Hours == nil || *need.Hours != 7.5 || need.Basis != "usual" || need.N != 14 ||
		need.Window.From != "2026-11-20" || need.Window.To != "2026-12-04" {
		t.Fatalf("sleep need %+v", need)
	}
	if exact.Inputs.SleepNeedH == nil || *exact.Inputs.SleepNeedH != 7.5 || exact.Inputs.TypicalWakeMin == nil || *exact.Inputs.TypicalWakeMin != 420 {
		t.Fatalf("evening fields must follow the published result: %+v", exact.Inputs)
	}
	p := exact.Result.Presentation
	if p == nil || exact.Result.Version != insight.WriteFormulaVersion || p.Night.BedtimeMin == nil || *p.Night.BedtimeMin != 1365 || p.Night.DefaultWakeMin != 420 || p.Preliminary.Mode == nil || *p.Preliminary.Mode != "moderate" ||
		p.Update.Facts[insight.FactReadiness] == nil || *p.Update.Facts[insight.FactReadiness] != 65 || p.DayParts.DayUntilHour != 19 {
		t.Fatalf("presentation block must read as published: %+v", p)
	}
}

// The update reason of a revision that replaced the delivered one comes from
// the facts dbt published with both results (no receipt arithmetic in Go), and
// from the receipt of a delivered revision that predates /3.
func TestInsightDayUpdateReasonFromPublishedFacts(t *testing.T) {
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
	exec(`update hdbt_state set shadow_enabled=true`)
	briefing := func(readiness int) *health.BriefingResponse {
		return &health.BriefingResponse{Date: unit.Today(), ReadinessToday: readiness, DailyDecision: &health.DailyDecision{ID: "d", Mode: "moderate"}}
	}
	a, err := unit.InsightDay(ctx, briefing(65))
	if err != nil {
		t.Fatal(err)
	}
	rules := `[{"reason":"illness_signal","test":"finding_appeared","key":"illness_like"},
 {"reason":"sleep_corrected","test":"fact_changed","key":"sleep_today_milli","null_changes":true},
 {"reason":"recovery_changed","test":"fact_changed","key":"readiness","null_changes":false}]`
	publish := func(hash string, readiness int) {
		exec(`insert into hdbt_decision_results select metric,decision_key,input_hash,formula_version,
 jsonb_build_object('schema','insight_day/'||formula_version,'policy_rev',$2::text,'verdict',jsonb_build_object('state','ready','mode','moderate'),
  'findings','[]'::jsonb,'lines','[]'::jsonb,'monitor','[]'::jsonb,'domains','[]'::jsonb,
  'presentation',jsonb_set(jsonb_set('`+completePresentationJSON+`'::jsonb,'{update,rules}',$3::jsonb),'{update,facts,readiness}',to_jsonb($4::int)))
 from hdbt_decision_inputs where metric='insight_day' and input_hash=$1`, hash, a.PolicyRev, rules, readiness)
	}
	publish(a.DesiredHash, 65)
	delivery := (&InsightDayRevision{Date: a.Date, InputHash: a.DesiredHash, PolicyRev: a.PolicyRev, Source: insight.SourceExact,
		Result: &insight.Result{Verdict: insight.ResultVerdict{Mode: "moderate"}}}).Delivery()
	ctxJSON, _ := json.Marshal(map[string]any{"insight": delivery})
	exec(`insert into report_history (id, delivery_key, revision, kind, format_revision, local_date, timezone, language, prepared_at, is_preview, plain_body, decision_id, context, ai_metadata, fallback_reason)
 values (gen_random_uuid(), 'report:morning:'||$1::text, 1, 'morning', 'v1', $1, 'UTC', 'en', now(), false, 'x', 'd', $2::jsonb, '{}', '')`, a.Date, string(ctxJSON))
	exec(`insert into report_delivery_attempts(id,report_id,format,body,status,reserved_at,error_code)
 select gen_random_uuid(), id, 'html', 'x', 'sent', now(), '' from report_history`)

	b, err := unit.InsightDay(ctx, briefing(40))
	if err != nil {
		t.Fatal(err)
	}
	publish(b.DesiredHash, 40)
	exact, err := unit.InsightDay(ctx, briefing(40))
	if err != nil || exact.Source != insight.SourceExact || exact.UpdateReason != "recovery_changed" {
		t.Fatalf("delivered readiness 65, now 40: %+v %v", exact, err)
	}
	// Same readiness in both published facts: nothing named changed.
	exec(`update hdbt_decision_results set result=jsonb_set(result,'{presentation,update,facts,readiness}','65') where input_hash=$1`, b.DesiredHash)
	same, err := unit.InsightDay(ctx, briefing(40))
	if err != nil || same.UpdateReason != "other" {
		t.Fatalf("equal published facts fall back to other: %q %v", same.UpdateReason, err)
	}
}
