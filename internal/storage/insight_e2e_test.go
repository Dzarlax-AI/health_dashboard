package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

// End-to-end check of the receipt contract with the real dbt worker. It runs in
// three steps driven by experiments/dbt_metrics/scripts/run_insight_e2e_local.sh
// (INSIGHT_E2E_DIR names the exchange directory); without it the tests skip.
//
//  1. TestInsightE2EWriteReceipt writes a synthetic receipt with the real Go
//     writer and exports its inputs and hash.
//  2. run_insight_e2e_local.py inserts the receipt into a dbt tenant fixture,
//     runs the worker and exports the published result.
//  3. TestInsightE2EReadPublished reads the result by the exact hash and renders
//     it for the API.

func e2eDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("INSIGHT_E2E_DIR")
	if dir == "" {
		t.Skip("INSIGHT_E2E_DIR is not set; run scripts/run_insight_e2e_local.sh")
	}
	return dir
}

const e2eDay = "2026-06-15"

func e2eInputs() *insight.Inputs {
	day, _ := time.Parse(time.DateOnly, e2eDay)
	wobble := []float64{0, 0.6, -0.6, 1, -1, 0.3, -0.3}
	base := map[string][2]float64{"resting_hr": {56, 1}, "hrv": {45, 2}, "wrist_temp": {35.8, 0.1}, "sleep_duration": {7.5, 0.3},
		"respiratory_rate": {15, 0.4}, "spo2": {97, 0.6}}
	wake, need := 450, 8.0
	in := &insight.Inputs{Date: e2eDay, PolicyRev: dbtmetrics.InsightPolicyRevision(), Mode: "moderate",
		IllnessConfidence: "none", Series: map[string][]insight.Point{}, NightPoints: map[string][]insight.Point{},
		TypicalWakeMin: &wake, SleepNeedH: &need, SleepNeedBasis: "goal"}
	readiness, eod := 65, 61
	in.Readiness = &readiness
	in.Energy = &insight.Energy{EOD: &eod, Capacity: 100}
	for off := 44; off >= 0; off-- {
		d := day.AddDate(0, 0, -off).Format(time.DateOnly)
		for key, b := range base {
			v := b[0] + wobble[off%7]*b[1]
			if off <= 1 && key == "hrv" {
				v = 36 // well under the usual range
			}
			switch key {
			case "respiratory_rate", "spo2":
				for _, delta := range []float64{-0.2, 0, 0.2} {
					in.NightPoints[key] = append(in.NightPoints[key], insight.Point{Date: d, Value: v + delta})
				}
			default:
				in.Series[key] = append(in.Series[key], insight.Point{Date: d, Value: v})
			}
		}
		in.SleepNights = append(in.SleepNights, d)
	}
	return in
}

func TestInsightE2EWriteReceipt(t *testing.T) {
	dir := e2eDir(t)
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	for _, stmt := range []string{hdbtDDL, decisionJournalDDL, `update hdbt_state set shadow_enabled=true;
 insert into settings(key,value) values('dbt_decision_capture_v1','true'),('dbt_decision_result_reads_v1','true') on conflict(key) do update set value='true'`} {
		if _, err := unit.pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	hash, enabled, err := unit.recordInsightReceipt(ctx, e2eInputs())
	if err != nil || !enabled {
		t.Fatalf("receipt write: %v enabled=%v", err, enabled)
	}
	var inputs json.RawMessage
	if err := unit.pool.QueryRow(ctx, `select inputs from hdbt_decision_inputs where metric='insight_day' and input_hash=$1`, hash).Scan(&inputs); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(map[string]any{"hash": hash, "date": e2eDay, "inputs": inputs})
	if err := os.WriteFile(filepath.Join(dir, "receipt.json"), out, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInsightE2EReadPublished(t *testing.T) {
	dir := e2eDir(t)
	raw, err := os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil {
		t.Fatalf("run the worker step first: %v", err)
	}
	var published struct {
		Hash   string          `json:"hash"`
		Date   string          `json:"date"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &published); err != nil {
		t.Fatal(err)
	}
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	for _, stmt := range []string{hdbtDDL, decisionJournalDDL, `update hdbt_state set shadow_enabled=true;
 insert into settings(key,value) values('dbt_decision_capture_v1','true'),('dbt_decision_result_reads_v1','true') on conflict(key) do update set value='true'`} {
		if _, err := unit.pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	hash, _, err := unit.recordInsightReceipt(ctx, e2eInputs())
	if err != nil || hash != published.Hash {
		t.Fatalf("the Go hash must equal the hash the worker published under: %q vs %q (%v)", hash, published.Hash, err)
	}
	if _, err := unit.pool.Exec(ctx, `insert into hdbt_decision_results select metric,decision_key,input_hash,formula_version,$2::jsonb
 from hdbt_decision_inputs where metric='insight_day' and input_hash=$1`, hash, published.Result); err != nil {
		t.Fatal(err)
	}
	res, captured, err := unit.readInsightResult(ctx, e2eDay, hash)
	if err != nil || res == nil || captured == nil {
		t.Fatalf("exact read of the worker result: %+v %v", res, err)
	}
	for _, lang := range []string{"en", "ru", "sr"} {
		view := insight.Render(insight.RenderInput{Lang: lang, Now: time.Date(2026, 6, 15, 8, 0, 0, 0, time.UTC), Source: insight.SourceExact,
			InputHash: hash, Result: res, Decision: &health.DailyDecision{ID: "d", Mode: "moderate"}, Readiness: 65, PastMorningCap: true})
		if view.Verdict == nil || view.Verdict.Title == "" || len(view.Monitor) != 6 || len(view.Findings) == 0 {
			t.Fatalf("%s: rendered view incomplete: verdict=%+v tiles=%d findings=%d", lang, view.Verdict, len(view.Monitor), len(view.Findings))
		}
		if view.Findings[0].Key != "hrv_below" {
			t.Fatalf("%s: HRV well below the usual range must lead: %+v", lang, view.Findings[0])
		}
		snap := &health.DailyInsightSnapshot{Date: e2eDay, Domains: []health.DailyInsightDomain{{Key: "recovery"}}}
		insight.ApplySnapshot(snap, view, false)
		if snap.Primary.Title != view.Verdict.Title {
			t.Fatalf("%s: API snapshot does not carry the revision", lang)
		}
	}
}
