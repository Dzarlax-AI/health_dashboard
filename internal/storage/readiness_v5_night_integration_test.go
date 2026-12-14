package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// Readiness formula 5 on the Go side (unit U3): every reader path takes the night series from the same
// macro, the receipt carries them, and a changed night dirties the dates that read it.

const v5Last = "2036-03-20"

// seedV5Fixture writes `count` nights ending at last: an episode 23:00-06:00 UTC per night, a heart rate
// point every 5 minutes, four SDNN points (one receipt, method sdnn), a daily sleep total and its
// daily_scores row. Every skipMod-th night (counted from the oldest) is missing entirely.
func seedV5Fixture(t *testing.T, db *DB, last string, count, skipMod int) {
	t.Helper()
	ctx := t.Context()
	lastDay, _ := time.Parse(time.DateOnly, last)
	first := lastDay.AddDate(0, 0, -(count - 1)).Format(time.DateOnly)
	keep := "true"
	if skipMod > 0 {
		keep = "(i % " + strconv.Itoa(skipMod) + ") <> " + strconv.Itoa(skipMod-1)
	}
	seedNightVitals(t, db, first, last, keep, "'e1'", `((day-1)::text||' 23:00:00+00')::timestamptz`, `(day::text||' 06:00:00+00')::timestamptz`)
	const days = `with days as (select d::date as day, (d::date - $1::date) as i from generate_series($1::date, $2::date, interval '1 day') d)`
	for _, q := range []string{
		days + `, rec as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select 'sleep_total', day::text||' 00:00:00 +0000','Apple Watch','hr', 7 + (i % 5) * 0.2, 'live','ok', rec.id from days cross join rec`,
		days + `insert into daily_scores(date,sleep_total) select day::text, 7 + (i % 5) * 0.2 from days
		on conflict(date) do update set sleep_total=excluded.sleep_total`,
	} {
		if _, err := db.pool.Exec(ctx, q, first, last); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	analyzeV5(t, db)
}

// seedNightVitals writes, for every day in from..to that keep (a SQL condition over day and i) accepts: a
// completed night and episode 23:00-06:00 UTC in the epoch epochExpr (SQL over day), a heart rate point
// every 5 minutes and four SDNN points carried by one receipt. Existing maintenance fixtures use it so
// their readiness has night vitals to score (formula 5 never reads day averages).
func seedNightVitals(t *testing.T, db *DB, from, to, keep, epochExpr, startExpr, endExpr string) {
	t.Helper()
	ctx := t.Context()
	const days = `with days as (select d::date as day, (d::date - $1::date) as i from generate_series($1::date, $2::date, interval '1 day') d)`
	k := `, kept as (select * from days where ` + keep + `)`
	stmts := []string{
		days + k + `
		insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,
			duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version,covered_interval_start,covered_interval_end)
		select day::text,7,'Apple Watch',` + epochExpr + `,'h'||day,'complete','plausible','final','eligible',now(),'v1',
			((day-1)::text||' 12:00:00+00')::timestamptz,(day::text||' 12:00:00+00')::timestamptz from kept`,
		days + k + `
		insert into completed_sleep_episode(episode_id,wake_date,start_at,end_at,source,source_epoch,input_hash,coverage_generation,capture_state,duration_assessment,observed_at)
		select 'ep'||day,day::text,` + startExpr + `,` + endExpr + `,
			'Apple Watch',` + epochExpr + `,'h','g','complete','plausible',now() from kept`,
		days + k + `,
		rec as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select 'heart_rate', to_char(ts at time zone 'UTC','YYYY-MM-DD HH24:MI:SS')||' +0000','Apple Watch','count/min',
			52 + ((extract(epoch from ts)::bigint / 300) % 7) - 3 + (k.i % 3), 'live','ok', rec.id
		from kept k cross join rec
		cross join lateral generate_series(` + startExpr + ` + interval '5 minutes', ` + endExpr + ` - interval '5 minutes', interval '5 minutes') ts`,
		days + k + `,
		s as (select to_char((` + startExpr + ` + (h || ' hours')::interval) at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS')||' +0000' as date,
		             (36 + (k.i % 5) * 2 + (floor(h::numeric)::int % 3))::real as qty
		      from (select * from kept) k cross join unnest(array['1','2.5','4','5']) h),
		rec as (insert into health_records(automation_name,content_type,payload)
		        select 'synthetic','application/json', jsonb_build_object('data',jsonb_build_object('metrics',jsonb_build_array(
		            jsonb_build_object('name','heart_rate_variability','units','ms','data',
		                (select coalesce(jsonb_agg(jsonb_build_object('date',s.date,'source','Apple Watch','qty',s.qty,'method','sdnn')),'[]'::jsonb) from s)))))::text
		        returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select 'heart_rate_variability', s.date,'Apple Watch','ms',s.qty,'live','ok', rec.id from s cross join rec`,
	}
	for _, q := range stmts {
		if _, err := db.pool.Exec(ctx, q, from, to); err != nil {
			t.Fatalf("seed night vitals: %v\n%s", err, q)
		}
	}
}

// analyzeV5 gives the planner statistics: the night macro joins several derived relations and a freshly
// seeded table without statistics makes it choose nested loops (production tables are analyzed by autovacuum).
func analyzeV5(t *testing.T, db *DB) {
	t.Helper()
	if _, err := db.pool.Exec(t.Context(), "analyze"); err != nil {
		t.Fatal(err)
	}
}

func v5Nights(t *testing.T, db *DB, date string) map[string]*readinessNightRow {
	t.Helper()
	nights, err := db.readinessNights(t.Context(), subtractDays(date, readinessNightWindowDays-1), date)
	if err != nil {
		t.Fatal(err)
	}
	return nights
}

func receiptKeys(t *testing.T, in readinessScoreInput) map[string]json.RawMessage {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		t.Fatal(err)
	}
	return keys
}

// receiptHeadline decides the headline of a formula 5 receipt with the macro the worker model and the
// Go evaluation run (readiness_headline_v5 over headline_v2).
func receiptHeadline(t *testing.T, db *DB, in readinessScoreInput) string {
	t.Helper()
	payload, err := json.Marshal([]readinessScoreInput{in})
	if err != nil {
		t.Fatal(err)
	}
	var key string
	err = db.pool.QueryRow(t.Context(), `with raw_inputs as (
		select "Date" as case_id,"Date" as target_date,"NightHR" as night_hr,"NightHRV" as night_hrv,
		       "HeadlineSleep" as h_sleep,"HeadlineAwake" as h_awake
		from jsonb_to_recordset($1::jsonb) as i("Date" text,"NightHR" jsonb,"NightHRV" jsonb,"HeadlineSleep" float8[],"HeadlineAwake" float8))
		select headline from (`+dbtmetrics.ReadinessHeadlineV5SQL("raw_inputs")+`) h`, json.RawMessage(payload)).Scan(&key)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// assertHeadlinePaths requires one headline across the warm and cold morning reads, the receipt, the
// briefing the today decision is built from and its captured receipt. It returns the key.
func assertHeadlinePaths(t *testing.T, db *DB, warm, cold *health.RawMetrics) string {
	t.Helper()
	ctx := t.Context()
	ls := health.GetStrings("en")
	hw, err := db.headlineSQL(ctx, *warm, ls)
	if err != nil {
		t.Fatal(err)
	}
	hc, err := db.headlineSQL(ctx, *cold, ls)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(hw, hc) {
		t.Fatalf("warm and cold headline differ: %+v vs %+v", hw, hc)
	}
	key := ""
	if hw != nil {
		key = hw.Key
	}
	in := morningReadinessInput(warm)
	if got := receiptHeadline(t, db, in); got != key {
		t.Fatalf("receipt headline %q, live headline %q", got, key)
	}
	if got := receiptHeadline(t, db, morningReadinessInput(cold)); got != key {
		t.Fatalf("cold receipt headline %q, live headline %q", got, key)
	}
	keys := receiptKeys(t, in)
	for _, k := range []string{"HeadlineSleep"} {
		if _, ok := keys[k]; !ok {
			t.Fatalf("formula 5 receipt lacks %s: %v", k, keys)
		}
	}
	for _, k := range []string{"HeadlineRHR", "HeadlineHRV"} {
		if _, ok := keys[k]; ok {
			t.Fatalf("formula 5 receipt carries %s: the headline reads the night series", k)
		}
	}
	projection, err := db.morningReadinessProjection(ctx, warm)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := db.computeBriefingSQL(ctx, warm, "en", &projection)
	if err != nil {
		t.Fatal(err)
	}
	briefingKey := ""
	if resp.Headline != nil {
		briefingKey = resp.Headline.Key
	}
	if briefingKey != key {
		t.Fatalf("briefing headline %q, live headline %q", briefingKey, key)
	}
	resp.RawMetrics = warm
	packet, _, err := todayBriefingCapture(resp, resp.Date)
	if err != nil {
		t.Fatal(err)
	}
	var captured struct {
		Headline  string
		Effective json.RawMessage
	}
	if err := json.Unmarshal(packet, &captured); err != nil || captured.Headline != key {
		t.Fatalf("captured headline %q, live %q (%v)", captured.Headline, key, err)
	}
	var effective readinessScoreInput
	if err := json.Unmarshal(captured.Effective, &effective); err != nil || !effective.NightMode {
		t.Fatalf("captured receipt is not formula 5: %v", err)
	}
	if got := receiptHeadline(t, db, effective); got != key {
		t.Fatalf("captured receipt decides %q, live headline %q", got, key)
	}
	return key
}

// One sparse fixture, every reader: the night series, the receipt, the score and the explanation counts
// are the same through the warm and the cold morning read, the history reader, the local replay and the
// published decision.
func TestReadinessV5SparseFixtureSameResultOnEveryPath(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	seedV5Fixture(t, db, v5Last, 45, 6)
	// A thin HRV night: two eligible points are not a night value (n >= 3).
	thin := subtractDays(v5Last, 2)
	if _, err := db.pool.Exec(ctx, `delete from metric_points where metric_name='heart_rate_variability'
		and substring(date,1,10)=$1 and date < $1||' 02:00:00 +0000'`, thin); err != nil {
		t.Fatal(err)
	}

	nights := v5Nights(t, db, v5Last)
	d := nights[v5Last]
	if d == nil || d.HR == nil || d.HRV == nil || d.HR.N != 83 || d.HRV.N != 4 || d.HRVQuality != "final" {
		t.Fatalf("night of %s: %+v", v5Last, d)
	}
	if n := nights[thin]; n == nil || n.HR == nil || n.HRV != nil {
		t.Fatalf("thin HRV night must keep the heart rate and lose HRV: %+v", n)
	}
	missing := 0
	for i := 0; i < readinessNightWindowDays; i++ {
		if nights[subtractDays(v5Last, i)] == nil {
			missing++
		}
	}
	if missing == 0 {
		t.Fatal("fixture is not sparse")
	}

	warm := db.rawMetricsFromDailyScoresAt(v5Last, true)
	cold := db.rawMetricsFromPoints(v5Last)
	if warm == nil || cold == nil || !warm.NightWindow || !cold.NightWindow {
		t.Fatalf("readers: warm=%v cold=%v", warm != nil, cold != nil)
	}
	if !reflect.DeepEqual(warm.NightHR, cold.NightHR) || !reflect.DeepEqual(warm.NightHRV, cold.NightHRV) || warm.NightHRVQuality != cold.NightHRVQuality {
		t.Fatalf("warm and cold night series differ:\n%+v\n%+v", warm.NightHR, cold.NightHR)
	}
	if len(warm.NightHR) == 0 || warm.NightHR[0].Date != v5Last || len(warm.NightHRV) == 0 {
		t.Fatalf("night series: %+v / %+v", warm.NightHR, warm.NightHRV)
	}
	// One cohort, newest first, calendar window D-29..D, one value per night.
	for i, n := range warm.NightHR {
		if n.Date > v5Last || n.Date < subtractDays(v5Last, 29) || (i > 0 && n.Date >= warm.NightHR[i-1].Date) {
			t.Fatalf("night series order/window: %+v", warm.NightHR)
		}
	}
	// Day averages never enter: a daytime point of the date leaves the receipt untouched.
	before, _ := json.Marshal(morningReadinessInput(warm))
	if _, err := db.pool.Exec(ctx, `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select 'heart_rate',$1||' 15:00:00 +0000','Apple Watch','count/min',160,'live','ok',(select min(id) from health_records)`, v5Last); err != nil {
		t.Fatal(err)
	}
	again := db.rawMetricsFromDailyScoresAt(v5Last, true)
	after, _ := json.Marshal(morningReadinessInput(again))
	if string(before) != string(after) {
		t.Fatalf("a daytime point changed the receipt (I1):\n%s\n%s", before, after)
	}
	// The headline reads the night series: the same key on every path, and daytime points and day
	// averages (a resting heart rate or HRV day average of the date) never move it.
	headlineBefore := assertHeadlinePaths(t, db, again, cold)
	if _, err := db.pool.Exec(ctx, `insert into daily_scores(date,rhr_avg,hrv_avg) values($1,99,5)
		on conflict(date) do update set rhr_avg=99,hrv_avg=5`, v5Last); err != nil {
		t.Fatal(err)
	}
	if headlineAfter := assertHeadlinePaths(t, db, db.rawMetricsFromDailyScoresAt(v5Last, true), db.rawMetricsFromPoints(v5Last)); headlineAfter != headlineBefore {
		t.Fatalf("a day average moved the headline: %q -> %q", headlineBefore, headlineAfter)
	}

	inWarm, inCold := morningReadinessInput(warm), morningReadinessInput(cold)
	keys := receiptKeys(t, inWarm)
	for _, k := range []string{"Date", "NightHR", "NightHRV", "NightHRVQuality", "Sleep", "SleepPresent", "LowQuality", "Illness"} {
		if _, ok := keys[k]; !ok {
			t.Fatalf("formula 5 receipt lacks %s: %v", k, keys)
		}
	}
	for _, k := range []string{"HRV", "RHR", "HRVPresent", "RHRPresent", "Provisional", "Samples"} {
		if _, ok := keys[k]; ok {
			t.Fatalf("formula 5 receipt carries the v4 key %s", k)
		}
	}
	projWarm, err := db.readReadinessScores(ctx, "morning", []readinessScoreInput{inWarm})
	if err != nil || len(projWarm) != 1 {
		t.Fatalf("warm score: %v %v", projWarm, err)
	}
	projCold, err := db.readReadinessScores(ctx, "morning", []readinessScoreInput{inCold})
	if err != nil || !reflect.DeepEqual(projWarm, projCold) {
		t.Fatalf("cold score differs: %+v vs %+v (%v)", projCold, projWarm, err)
	}
	p := projWarm[0]
	if !p.HasScore() || !slices.Equal(p.ComponentsPresent, []string{"hrv", "rhr", "sleep"}) {
		t.Fatalf("expected a full score from the fixture, got %+v", p)
	}

	// History reader: the same night series for the date.
	sleepMap := map[string]float64{}
	_, _, sleepMap, err = db.readinessSourceMaps(ctx, subtractDays(v5Last, 31), v5Last)
	if err != nil {
		t.Fatal(err)
	}
	hist := readinessHistoryInputs([]string{v5Last}, sleepMap, nights)[0]
	if !reflect.DeepEqual(hist.NightHR, inWarm.NightHR) || !reflect.DeepEqual(hist.NightHRV, inWarm.NightHRV) {
		t.Fatal("history reader night series differ from the morning series")
	}
	points, err := db.computeReadinessHistoryAt(ctx, 1, v5Last)
	if err != nil || len(points) != 1 || points[0].Date != v5Last {
		t.Fatalf("history point: %+v %v", points, err)
	}
	histScore, err := db.readReadinessScores(ctx, "history", []readinessScoreInput{hist})
	if err != nil || points[0].Score != histScore[0].RawScore {
		t.Fatalf("history chart %d vs reader %+v (%v)", points[0].Score, histScore, err)
	}

	// Local replay recomputes the nights from the points and scores the receipt again.
	packet := LocalReadinessDecision{FormulaVersion: ScoreVersion, Reader: "morning", Input: inWarm, Result: p}
	if err := db.verifyNightLocalReadiness(ctx, packet); err != nil {
		t.Fatalf("local replay: %v", err)
	}
	packet.Result.RawScore++
	if err := db.verifyNightLocalReadiness(ctx, packet); err == nil {
		t.Fatal("a tampered result must not replay")
	}

	// Published decision: journal, publish, read back through the worker's result row.
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("update hdbt_state set shadow_enabled=false")
	if _, err := db.readReadinessScores(ctx, "morning", []readinessScoreInput{inWarm}); err != nil {
		t.Fatal(err)
	}
	var formula int
	if err := db.pool.QueryRow(ctx, `select formula_version from hdbt_decision_inputs where metric='readiness' limit 1`).Scan(&formula); err != nil || formula != ScoreVersion {
		t.Fatalf("journaled receipt formula = %d (%v), want %d", formula, err, ScoreVersion)
	}
	exec("insert into hdbt_decision_results(metric,decision_key,input_hash,formula_version,result) select metric,decision_key,input_hash,formula_version,result from hdbt_decision_inputs where metric='readiness'")
	exec("update hdbt_state set shadow_enabled=true")
	published, source, err := db.readReadinessScoresSource(ctx, "morning", []readinessScoreInput{inWarm})
	if err != nil || source != ProvenanceDBT || !reflect.DeepEqual(published, projWarm) {
		t.Fatalf("published decision: source=%s %+v vs %+v (%v)", source, published, projWarm, err)
	}

	// Explanation counts are the calendar baseline counts of the cohort, never total minus 7.
	e, err := db.buildMorningReadinessExplanation(ctx, inWarm, "", "", time.UTC)
	if err != nil {
		t.Fatalf("explanation: %v", err)
	}
	if e.FormulaVersion != ScoreVersion || e.InputHash == "" {
		t.Fatalf("explanation formula/hash: %+v", e)
	}
	wantN := func(pick func(*readinessNightRow) *readinessNightChannel) int {
		n := 0
		anchor := pick(nights[v5Last])
		for i := 7; i <= 29; i++ {
			if r := nights[subtractDays(v5Last, i)]; r != nil && anchor.sameCohort(pick(r)) {
				n++
			}
		}
		return n
	}
	got := map[string]int{}
	for _, b := range e.Baselines {
		got[b.Key] = b.N
	}
	if got["rhr"] != wantN(pickNightHR) || got["hrv"] != wantN(pickNightHRV) {
		t.Fatalf("explanation baseline counts %v, want rhr=%d hrv=%d", got, wantN(pickNightHR), wantN(pickNightHRV))
	}
	for _, in := range e.Inputs {
		if in.Key == "rhr_today" && (in.Window != "night" || in.N != 83 || in.Source != "Apple Watch") {
			t.Fatalf("night input: %+v", in)
		}
	}
	for _, in := range e.Inputs {
		if in.Key == "rhr_today" && (in.NightDate != v5Last || in.CoverageH == nil || *in.CoverageH <= 0) {
			t.Fatalf("night input facts: %+v", in)
		}
		if in.Window == "7n" && (in.NightDate != "" || in.CoverageH != nil) {
			t.Fatalf("recent-nights input must not carry the night facts: %+v", in)
		}
	}
	// Optional formula 5 fields: the basis follows the components that made the score.
	if e.ComponentsTotal == nil || *e.ComponentsTotal != 3 || e.ComponentsUsed == nil || *e.ComponentsUsed != len(e.Components) {
		t.Fatalf("components used/total: %v/%v for %d components", e.ComponentsUsed, e.ComponentsTotal, len(e.Components))
	}
	if wantBasis := map[bool]string{true: "full", false: "partial"}[len(e.Components) == 3]; e.ComponentsBasis != wantBasis {
		t.Fatalf("components basis %q, want %q", e.ComponentsBasis, wantBasis)
	}
}

// No night is ever 0 or an average: a profile without episodes has no component and no latest value;
// after a gap over 30 days the channel is absent and the last night keeps its own date.
func TestReadinessV5NoEpisodesAndGapOver30Days(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()

	// No episodes at all: heart rate points exist but no night.
	seedV5Fixture(t, db, v5Last, 40, 0)
	if _, err := db.pool.Exec(ctx, `delete from completed_sleep_episode; delete from completed_night_sleep`); err != nil {
		t.Fatal(err)
	}
	d := db.rawMetricsFromDailyScoresAt(v5Last, true)
	if d == nil || !d.NightWindow || len(d.NightHR) != 0 || len(d.NightHRV) != 0 || d.LatestNightHR != nil || d.LatestNightHRV != nil {
		t.Fatalf("a profile without episodes has no night values: %+v", d)
	}
	in := morningReadinessInput(d)
	got, err := db.readReadinessScores(ctx, "morning", []readinessScoreInput{in})
	if err != nil || len(got) != 1 || slices.Contains(got[0].ComponentsPresent, "hrv") || slices.Contains(got[0].ComponentsPresent, "rhr") {
		t.Fatalf("components without nights: %+v %v", got, err)
	}
	hr, hrv, err := db.LatestNightComponents(ctx, v5Last)
	if err != nil || hr != nil || hrv != nil {
		t.Fatalf("latest without any night: %+v %+v %v", hr, hrv, err)
	}
}

func TestReadinessV5LatestNightAcrossGapAndAsOf(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	old := "2036-01-20"
	seedV5Fixture(t, db, old, 12, 0)
	// 60 days later, nothing recorded for the date.
	date := subtractDays(old, -60)
	if _, err := db.pool.Exec(ctx, `insert into daily_scores(date,sleep_total) values($1,7) on conflict do nothing`, date); err != nil {
		t.Fatal(err)
	}
	hr, hrv, err := db.LatestNightComponents(ctx, date)
	if err != nil || hr == nil || hrv == nil || hr.Date != old || hrv.Date != old || hr.N != 83 || hr.Source != "Apple Watch" {
		t.Fatalf("latest after a gap over 30 days: %+v %+v %v", hr, hrv, err)
	}
	// As-of bound: reading the history of an earlier date never sees later nights.
	hr, _, err = db.LatestNightComponents(ctx, subtractDays(old, 3))
	if err != nil || hr == nil || hr.Date != subtractDays(old, 3) {
		t.Fatalf("as-of %s: %+v %v", subtractDays(old, 3), hr, err)
	}
	if hr, hrv, err = db.LatestNightComponents(ctx, subtractDays(old, 40)); err != nil || hr != nil || hrv != nil {
		t.Fatalf("before the first night: %+v %+v %v", hr, hrv, err)
	}
	d := db.rawMetricsFromDailyScoresAt(date, true)
	if d == nil || len(d.NightHR) != 0 || d.LatestNightHR == nil || d.LatestNightHR.Date != old {
		t.Fatalf("morning read after the gap: %+v", d)
	}
	if in := morningReadinessInput(d); len(in.NightHR) != 0 || len(in.NightHRV) != 0 {
		t.Fatal("the latest night must not enter the receipt")
	}
}

// rebuildReadinessRange recomputes daily_scores.readiness over [from, to] the way cache maintenance does.
func rebuildReadinessRange(t *testing.T, db *DB, from, to string) {
	t.Helper()
	if err := db.rebuildMaintenanceDependenciesRange(t.Context(), from, to, "UTC"); err != nil {
		t.Fatal(err)
	}
}

func readinessColumns(t *testing.T, db *DB) map[string]string {
	t.Helper()
	rows, err := db.pool.Query(t.Context(), `select date, coalesce(readiness::text,'NULL')||'/'||coalesce(score_version::text,'NULL') from daily_scores order by date`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var d, v string
		if err := rows.Scan(&d, &v); err != nil {
			t.Fatal(err)
		}
		out[d] = v
	}
	return out
}

func v5DirtyDates(t *testing.T, db *DB) []string {
	t.Helper()
	st, err := db.LoadCacheMaintenance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(st.Dirty))
	for d := range st.Dirty {
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

// Incremental repair (from the earliest dirty date minus the repair lead, to today) equals a clean rebuild
// after each kind of change to a past night, and a revoked published value is replaced.
func TestReadinessV5IncrementalRepairEqualsCleanRebuild(t *testing.T) {
	first := subtractDays(v5Last, 44)
	changes := []struct {
		name  string
		apply func(t *testing.T, db *DB)
	}{
		{"point marked suspect", func(t *testing.T, db *DB) {
			ctx := t.Context()
			night := subtractDays(v5Last, 10)
			tx, err := db.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			state, err := lockCacheMaintenanceRow(ctx, tx)
			if err != nil {
				t.Fatal(err)
			}
			// Enough points flagged that the night falls under the minimum.
			rows, err := tx.Query(ctx, `update metric_points set quality='suspect'
				where metric_name='heart_rate' and date >= $1||' 23:05:00 +0000' and date < $2||' 05:00:00 +0000' and date >= $3
				returning substring(date,1,10), qty>0`, subtractDays(night, 1), night, subtractDays(night, 1))
			if err != nil {
				t.Fatal(err)
			}
			if _, _, n, err := db.recordQualityChanges(ctx, tx, state, "heart_rate", rows); err != nil || n == 0 {
				t.Fatalf("flagged %d: %v", n, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}},
		{"late night points", func(t *testing.T, db *DB) {
			night := subtractDays(v5Last, 12)
			id, err := db.InsertRaw(Record{AutomationName: "late", ContentType: "application/json", Payload: "{}"})
			if err != nil {
				t.Fatal(err)
			}
			var pts []MetricPoint
			// Late points of the evening before the night (previous calendar date) and of the morning.
			for m := 0; m < 120; m++ {
				at := time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC)
				base, _ := time.Parse(time.DateOnly, night)
				at = base.Add(time.Duration(m)*2*time.Minute + 30*time.Second)
				pts = append(pts, MetricPoint{MetricName: "heart_rate", Units: "count/min", Date: at.Format("2006-01-02 15:04:05 -0700"), Qty: 120, Source: "Apple Watch"})
			}
			if err := db.InsertPoints(id, pts); err != nil {
				t.Fatal(err)
			}
		}},
		{"episode replaced", func(t *testing.T, db *DB) {
			night := subtractDays(v5Last, 8)
			day, _ := time.ParseInLocation(time.DateOnly, night, db.reportTZLocation())
			end := time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, db.reportTZLocation())
			start := end.AddDate(0, 0, -1)
			cov := SleepPeriodCoverageCommitment{WakeDate: night, SourceEpoch: "e1", CaptureCompleteness: health.SleepBalanceCoverageComplete,
				CoverageGeneration: "g2", CoveredIntervalStart: start, CoveredIntervalEnd: end, ObservedAt: time.Now(), InputHash: "cov-2"}
			// The night now ends at 03:00 and starts at 00:00: another window, another median.
			ep := CompletedSleepEpisodeCommitment{EpisodeID: "ep-shifted", WakeDate: night, Start: time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC),
				End: time.Date(day.Year(), day.Month(), day.Day(), 3, 0, 0, 0, time.UTC), Source: "Apple Watch", SourceEpoch: "e1", InputHash: "ep-2",
				CoverageGeneration: "g2", CaptureState: health.SleepBalanceCoverageComplete, DurationAssessment: health.NightDurationPlausible, ObservedAt: time.Now()}
			if changed, err := db.ApplySleepPeriodSnapshot(t.Context(), cov, []CompletedSleepEpisodeCommitment{ep}); err != nil || !changed {
				t.Fatalf("snapshot changed=%v: %v", changed, err)
			}
		}},
	}
	for _, c := range changes {
		t.Run(c.name, func(t *testing.T) {
			db, done := testDB(t)
			defer done()
			ctx := t.Context()
			seedV5Fixture(t, db, v5Last, 45, 0)
			// Past nights are separated enough for the change to matter: vary night values.
			rebuildReadinessRange(t, db, first, v5Last)
			captured, err := db.CaptureCacheDirty(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.CompleteCacheDirty(ctx, captured); err != nil {
				t.Fatal(err)
			}
			baseline := readinessColumns(t, db)
			if baseline[v5Last] == "NULL/NULL" || !strings.HasSuffix(baseline[v5Last], fmt.Sprintf("/%d", ScoreVersion)) {
				t.Fatalf("baseline score of %s: %q", v5Last, baseline[v5Last])
			}

			c.apply(t, db)
			dirty := v5DirtyDates(t, db)
			if len(dirty) == 0 {
				t.Fatal("the change marked no date dirty")
			}
			// Repair as RepairHistoricalDependencies does: lead days before the earliest dirty date, to today.
			repairFrom := subtractDays(dirty[0], maintenanceRepairLeadDays)
			if repairFrom < first {
				repairFrom = first
			}
			rebuildReadinessRange(t, db, repairFrom, v5Last)
			incremental := readinessColumns(t, db)

			if _, err := db.pool.Exec(ctx, `update daily_scores set readiness=null, score_version=null`); err != nil {
				t.Fatal(err)
			}
			rebuildReadinessRange(t, db, first, v5Last)
			clean := readinessColumns(t, db)
			if !reflect.DeepEqual(incremental, clean) {
				for d, v := range clean {
					if incremental[d] != v {
						t.Errorf("%s: incremental %s, clean %s", d, incremental[d], v)
					}
				}
				t.Fatalf("incremental repair differs from the clean rebuild (dirty %v, repair from %s)", dirty, repairFrom)
			}
			changed := 0
			for d, v := range clean {
				if baseline[d] != v {
					changed++
				}
			}
			if changed == 0 {
				t.Fatalf("the change did not move any score; the fixture does not exercise it (dirty %v)", dirty)
			}
		})
	}
}

// A revoked night value: the published decision of the old input is no longer served, the explanation and
// the latest-with-date fall back to the previous night.
func TestReadinessV5RevokedValueFallsBackToThePreviousNight(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	seedV5Fixture(t, db, v5Last, 45, 0)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	d := db.rawMetricsFromDailyScoresAt(v5Last, true)
	in := morningReadinessInput(d)
	exec("update hdbt_state set shadow_enabled=false")
	oldScore, err := db.readReadinessScores(ctx, "morning", []readinessScoreInput{in})
	if err != nil || !oldScore[0].HasScore() {
		t.Fatalf("score: %+v %v", oldScore, err)
	}
	exec("insert into hdbt_decision_results(metric,decision_key,input_hash,formula_version,result) select metric,decision_key,input_hash,formula_version,result from hdbt_decision_inputs where metric='readiness'")
	exec("update hdbt_state set shadow_enabled=true")
	if _, src, err := db.readReadinessScoresSource(ctx, "morning", []readinessScoreInput{in}); err != nil || src != ProvenanceDBT {
		t.Fatalf("published before the revocation: %s %v", src, err)
	}
	hr, hrv, err := db.LatestNightComponents(ctx, v5Last)
	if err != nil || hr == nil || hr.Date != v5Last || hrv == nil || hrv.Date != v5Last {
		t.Fatalf("latest before: %+v %+v %v", hr, hrv, err)
	}

	// The night's heart rate and HRV points are revoked (suspect): both channels lose the night of the date.
	exec(`update metric_points set quality='suspect' where metric_name in ('heart_rate','heart_rate_variability')
		and date >= $1||' 23:00:00 +0000' and date < $2||' 06:00:00 +0000'`, subtractDays(v5Last, 1), v5Last)
	d = db.rawMetricsFromDailyScoresAt(v5Last, true)
	revoked := morningReadinessInput(d)
	if len(revoked.NightHR) != 0 || len(revoked.NightHRV) != 0 {
		t.Fatalf("the revoked night is still in the receipt: %d / %d", len(revoked.NightHR), len(revoked.NightHRV))
	}
	got, src, err := db.readReadinessScoresSource(ctx, "morning", []readinessScoreInput{revoked})
	if err != nil || src != ProvenanceGo {
		t.Fatalf("a changed input must not be answered by the old publication: %s %v", src, err)
	}
	if slices.Contains(got[0].ComponentsPresent, "hrv") || slices.Contains(got[0].ComponentsPresent, "rhr") {
		t.Fatalf("revoked channels still scored: %+v", got[0])
	}
	if d.LatestNightHR == nil || d.LatestNightHR.Date != subtractDays(v5Last, 1) || d.LatestNightHRV == nil || d.LatestNightHRV.Date != subtractDays(v5Last, 1) {
		t.Fatalf("latest-with-date must fall back to the previous night: %+v %+v", d.LatestNightHR, d.LatestNightHRV)
	}
	if got[0].Status == "" || got[0].RawScore == oldScore[0].RawScore && slices.Equal(got[0].ComponentsPresent, oldScore[0].ComponentsPresent) {
		t.Fatalf("the decision must be replaced: %+v vs %+v", got[0], oldScore[0])
	}
	_ = context.Background
}

// withLegacyReadinessInputs runs a fixture that pins formula 4 (day-average HRV/RHR) on the legacy inputs.
func withLegacyReadinessInputs() func() {
	old := readinessNightWindowDisabled
	readinessNightWindowDisabled = true
	return func() { readinessNightWindowDisabled = old }
}

// A headline that fires caps the formula 5 score at 65 through the same macro on every path: a night heart
// rate far under the usual after a 6 h sleep scores above 65 and is capped by the sleep_debt headline; the
// history reader never applies the headline; a stress headline needs two signals (the night heart rate over
// the usual and the short sleep). The HRV points are not edited: the night HRV is read from its receipt.
func TestReadinessV5HeadlineCapsOnEveryPath(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	seedV5Fixture(t, db, v5Last, 45, 6)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	// Night of v5Last: heart rate 6 bpm lower; sleep 6.0 h.
	exec(`update metric_points set qty=qty-6 where metric_name='heart_rate'
		and date >= (($1::date-1)::text||' 23:00:00') and date <= ($1||' 06:00:00 +0000')`, v5Last)
	exec(`update metric_points set qty=6.0 where metric_name='sleep_total' and substring(date,1,10)=$1`, v5Last)
	exec(`update daily_scores set sleep_total=6.0 where date=$1`, v5Last)

	warm := db.rawMetricsFromDailyScoresAt(v5Last, true)
	cold := db.rawMetricsFromPoints(v5Last)
	if warm == nil || cold == nil || len(warm.NightHR) == 0 || len(warm.NightHRV) == 0 {
		t.Fatalf("readers: warm=%v cold=%v", warm != nil, cold != nil)
	}
	if key := assertHeadlinePaths(t, db, warm, cold); key != "sleep_debt" {
		t.Fatalf("headline %q, want sleep_debt (sleep %v)", key, warm.Sleep)
	}
	for name, d := range map[string]*health.RawMetrics{"warm": warm, "cold": cold} {
		scores, err := db.readReadinessScores(ctx, "morning", []readinessScoreInput{morningReadinessInput(d)})
		if err != nil || len(scores) != 1 {
			t.Fatalf("%s score: %v %v", name, scores, err)
		}
		p := scores[0]
		if p.RawScore <= 65 || p.DisplayScore != 65 || p.CapReason != "sleep_debt_headline" || p.Confidence != health.ReadinessConfidenceProvisional {
			t.Fatalf("%s: the sleep_debt headline must cap the score at 65: %+v", name, p)
		}
		// Local replay: the night series are recomputed and the receipt is scored again with the same headline.
		packet := LocalReadinessDecision{FormulaVersion: ScoreVersion, Reader: "morning", Input: morningReadinessInput(d), Result: p}
		if err := db.verifyNightLocalReadiness(ctx, packet); err != nil {
			t.Fatalf("%s local replay: %v", name, err)
		}
		// The replay of a receipt whose headline inputs were removed cannot keep the cap.
		stripped := packet
		stripped.Input.HeadlineSleep, stripped.Input.HeadlineAwake = nil, nil
		if err := db.verifyNightLocalReadiness(ctx, stripped); err == nil {
			t.Fatalf("%s: a receipt without headline inputs must not replay the capped result", name)
		}
	}
	// The history reader of the same date has no headline and no cap.
	nights := v5Nights(t, db, v5Last)
	_, _, sleepMap, err := db.readinessSourceMaps(ctx, subtractDays(v5Last, 31), v5Last)
	if err != nil {
		t.Fatal(err)
	}
	hist := readinessHistoryInputs([]string{v5Last}, sleepMap, nights)[0]
	if _, ok := receiptKeys(t, hist)["HeadlineSleep"]; ok {
		t.Fatal("a history receipt carries no headline inputs")
	}
	if got := receiptHeadline(t, db, hist); got != "" {
		t.Fatalf("history receipt headline %q", got)
	}
	scores, err := db.readReadinessScores(ctx, "history", []readinessScoreInput{hist})
	if err != nil || scores[0].CapReason != "" || scores[0].DisplayScore != scores[0].RawScore {
		t.Fatalf("history score: %+v %v", scores, err)
	}

	// Stress: the night heart rate 8 bpm over the usual (+14 on the edited night) and the 6 h sleep.
	exec(`update metric_points set qty=qty+14 where metric_name='heart_rate'
		and date >= (($1::date-1)::text||' 23:00:00') and date <= ($1||' 06:00:00 +0000')`, v5Last)
	warm, cold = db.rawMetricsFromDailyScoresAt(v5Last, true), db.rawMetricsFromPoints(v5Last)
	if key := assertHeadlinePaths(t, db, warm, cold); key != "stress" {
		t.Fatalf("headline %q, want stress (night HR %v)", key, warm.NightHR[0].Value)
	}
}

// A score of an older formula on a date the current formula cannot score
// (no night and no sleep, only a day value) is cleared by both rebuild paths,
// and no date of the span keeps an older score version.
func TestReadinessV5RebuildClearsOlderFormulaScores(t *testing.T) {
	for _, path := range []string{"range", "per-date"} {
		t.Run(path, func(t *testing.T) {
			db, done := testDB(t)
			defer done()
			ctx := t.Context()
			seedV5Fixture(t, db, v5Last, 40, 0)
			stale := subtractDays(v5Last, 60)
			if _, err := db.pool.Exec(ctx, `insert into daily_scores (date, hrv_avg, rhr_avg, readiness, score_version)
				values ($1, 45, 58, 53, 4) on conflict (date) do update set hrv_avg=45, rhr_avg=58, readiness=53, score_version=4`, stale); err != nil {
				t.Fatal(err)
			}
			from := subtractDays(v5Last, 61)
			if path == "range" {
				rebuildReadinessRange(t, db, from, v5Last)
			} else {
				for d := from; d <= v5Last; d, _ = addDay(d) {
					if err := db.rebuildMaintenanceDependencies(ctx, d, "UTC"); err != nil {
						t.Fatal(err)
					}
				}
			}
			cols := readinessColumns(t, db)
			// A cleared score keeps no version (clearWithdrawnReadiness), so no
			// older version is left to flag the span as stale.
			if got := cols[stale]; got != "NULL/NULL" {
				t.Fatalf("stale date %s = %s, want NULL/NULL", stale, got)
			}
			for d, v := range cols {
				if d >= from && d <= v5Last && v != "NULL/NULL" && !strings.HasSuffix(v, fmt.Sprintf("/%d", ScoreVersion)) {
					t.Fatalf("date %s = %s, not on score version %d", d, v, ScoreVersion)
				}
			}
		})
	}
}

// The morning before the noon commitment: the night row is partial and has no episodes yet. The night
// values come from the owner's stage points, so the morning score has all three components.
func TestReadinessV5ProvisionalNightBeforeNoonCommitment(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()

	seedV5Fixture(t, db, v5Last, 40, 0)
	for _, q := range []string{
		`delete from completed_sleep_episode where wake_date = '` + v5Last + `'`,
		`update completed_night_sleep set capture_completeness = 'partial', finalization_state = 'provisional',
			claim_eligibility = 'ineligible' where wake_date = '` + v5Last + `'`,
		`with rec as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select m, d, 'Apple Watch', 'hr', q, 'live', 'ok', rec.id from rec cross join (values
			('sleep_core', '2036-03-19 23:00:00 +0000', 3.0::real), ('sleep_deep', '2036-03-20 02:00:00 +0000', 1.0),
			('sleep_core', '2036-03-20 03:00:00 +0000', 3.0)) v(m, d, q)`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	d := db.rawMetricsFromDailyScoresAt(v5Last, true)
	if d == nil || len(d.NightHR) == 0 || d.NightHR[0].Date != v5Last || len(d.NightHRV) == 0 || d.NightHRV[0].Date != v5Last {
		t.Fatalf("the provisional night has night values: %+v", d)
	}
	got, err := db.readReadinessScores(ctx, "morning", []readinessScoreInput{morningReadinessInput(d)})
	if err != nil || len(got) != 1 || !slices.Contains(got[0].ComponentsPresent, "hrv") || !slices.Contains(got[0].ComponentsPresent, "rhr") {
		t.Fatalf("morning components of the provisional night: %+v %v", got, err)
	}

	// Without stage points the partial night still has no value.
	if _, err := db.pool.Exec(ctx, `delete from metric_points where metric_name in ('sleep_core','sleep_deep')`); err != nil {
		t.Fatal(err)
	}
	d = db.rawMetricsFromDailyScoresAt(v5Last, true)
	if d == nil || (len(d.NightHR) > 0 && d.NightHR[0].Date == v5Last) {
		t.Fatalf("a partial night without stages has no night value: %+v", d)
	}
}
