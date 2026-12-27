package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
	"health-receiver/internal/testdb"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type screenReadsFixtureEnv struct {
	db     *storage.DB
	h      *Handler
	mux    *http.ServeMux
	admin  *pgxpool.Pool
	schema string
}

// screenReadsFixture is a full-contract tenant schema with a handler and the
// routes behind an API key, plus today as the newest observed day with a night,
// 30 days of history and a cold readiness cache.
func screenReadsFixture(t *testing.T) screenReadsFixtureEnv {
	t.Helper()
	dsn := testdb.DSN(t)
	ctx := t.Context()
	admin, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := testdb.SchemaName("screen_reads")
	if err := testdb.CreateSchema(ctx, admin, schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testdb.DropSchema(context.Background(), admin, schema) })
	// A plain pool handle (not a sleep rollout tenant): its readiness history
	// is the cached one, which a cold cache fills with a background save.
	scoped, err := testdb.NewPool(ctx, dsn, schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(scoped.Close)
	db := storage.NewFromPool(scoped)
	if err := db.MigrateSchemaContractContext(ctx); err != nil {
		t.Fatal(err)
	}
	mgr := &tenants.Manager{}
	if err := mgr.SetLegacyMode(db, "screen-reads", ""); err != nil {
		t.Fatal(err)
	}
	h := New(mgr, nil, false)
	mux := http.NewServeMux()
	h.Register(mux)
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC()
	seedNights(t, scoped, today.AddDate(0, 0, -44).Format(time.DateOnly), today.Format(time.DateOnly))
	id, err := db.InsertRaw(storage.Record{ContentType: "application/json", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	var points []storage.MetricPoint
	for i := 0; i < 30; i++ {
		day := today.AddDate(0, 0, -i).Format(time.DateOnly)
		points = append(points, storage.MetricPoint{MetricName: "step_count", Units: "count", Date: day + " 12:00:00 +0000", Qty: 6000 + float64(i*100), Source: "Apple Watch"})
	}
	if err := db.InsertPoints(id, points); err != nil {
		t.Fatal(err)
	}
	if _, err := scoped.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,sample_count,min_val,max_val) VALUES('step_count',$1,'synthetic',10,1,10,10)`, today.Format(time.DateOnly)+" 08"); err != nil {
		t.Fatal(err)
	}
	// Cold readiness cache: no scored day stored yet.
	if _, err := scoped.Exec(ctx, `UPDATE daily_scores SET readiness = NULL, score_version = NULL`); err != nil {
		t.Fatal(err)
	}
	return screenReadsFixtureEnv{db: db, h: h, mux: mux, admin: scoped, schema: schema}
}

func (f screenReadsFixtureEnv) get(t *testing.T, path string) []byte {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("X-API-Key", "screen-reads")
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s: HTTP %d: %s", path, w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}

func (f screenReadsFixtureEnv) fingerprint(t *testing.T) map[string]string {
	t.Helper()
	ctx := t.Context()
	rows, err := f.admin.Query(ctx, `SELECT table_name FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_type = 'BASE TABLE' ORDER BY table_name`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string, len(tables))
	for _, table := range tables {
		var count int
		var hash string
		q := fmt.Sprintf(`SELECT count(*), coalesce(md5(string_agg(x::text, '|' ORDER BY x::text)), '') FROM %s x`, pgx.Identifier{table}.Sanitize())
		if err := f.admin.QueryRow(ctx, q).Scan(&count, &hash); err != nil {
			t.Fatalf("fingerprint %s: %v", table, err)
		}
		out[table] = fmt.Sprintf("%d/%s", count, hash)
	}
	return out
}

func changedTables(before, after map[string]string) []string {
	var changed []string
	for table, fp := range after {
		if before[table] != fp {
			changed = append(changed, table)
		}
	}
	slices.Sort(changed)
	return changed
}

func canonicalJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// canonicalBody re-encodes a response body the way a struct encodes (sorted
// map keys, no insignificant whitespace) so a route body and a function result
// compare byte for byte.
func canonicalBody(t *testing.T, body []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatal(err)
	}
	return canonicalJSON(t, v)
}

// journalSet is what the decision journal and the insight receipts hold: one
// line per captured input of every metric.
func (f screenReadsFixtureEnv) journalSet(t *testing.T) []string {
	t.Helper()
	rows, err := f.admin.Query(t.Context(), `SELECT metric || '/' || formula_version || '/' || decision_key || '/' || input_hash FROM hdbt_decision_inputs ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	set, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func (f screenReadsFixtureEnv) savedReadiness(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := f.admin.QueryRow(t.Context(), `SELECT count(*) FROM daily_scores WHERE readiness IS NOT NULL`).Scan(&n); err == nil && n > 0 {
			time.Sleep(time.Second) // the save writes every date
			var all string
			if err := f.admin.QueryRow(t.Context(), `SELECT string_agg(date || '=' || readiness, ',' ORDER BY date) FROM daily_scores WHERE readiness IS NOT NULL`).Scan(&all); err != nil {
				t.Fatal(err)
			}
			return all
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the readiness save never happened")
	return ""
}

// The screen path has the effects of the released routes: on the same data, the
// screen reads leave the same decision-journal inputs (readiness, today_briefing,
// today_decision, ... and the insight_day receipt of a fallback revision) and the
// same saved readiness scores as the three routes do, and return the same values.
func TestScreenReadsHaveTheEffectsOfTheRoutes(t *testing.T) {
	routes, screen := screenReadsFixture(t), screenReadsFixture(t)
	var routeKicks, screenKicks []string
	routes.h.ensureBriefingAI = func(_ *storage.DB, _ storage.AIConfig, lang string) bool {
		routeKicks = append(routeKicks, lang)
		return false
	}
	screen.h.ensureBriefingAI = func(_ *storage.DB, _ storage.AIConfig, lang string) bool {
		screenKicks = append(screenKicks, lang)
		return false
	}
	ctx := t.Context()
	now := time.Now()
	to := now.UTC().Format(time.DateOnly)
	from := now.UTC().AddDate(0, 0, -6).Format(time.DateOnly)

	routeBriefing := routes.get(t, "/api/health-briefing?lang=en")
	routeToday := routes.get(t, "/api/today-insights?lang=en")
	routeReadiness := routes.get(t, "/api/readiness-history?days=30")
	routeQuantity := routes.get(t, "/api/metrics/data?metric=step_count&bucket=day&view=quantity&from="+from+"&to="+to)

	briefing, err := screen.h.ScreenBriefing(ctx, screen.db, screen.schema, "en")
	if err != nil || briefing == nil || briefing.DailyDecision == nil {
		t.Fatalf("briefing: %+v, %v", briefing, err)
	}
	today, err := screen.h.ScreenTodayInsights(ctx, screen.db, screen.schema, "en", now)
	if err != nil || today.DailyInsightSnapshot == nil || today.Verdict == nil || today.Verdict.Revision.Source != "fallback" {
		t.Fatalf("today insight: %+v, %v", today, err)
	}
	readiness, err := ScreenReadinessResponse(ctx, screen.db, 30)
	if err != nil || len(readiness.Points) == 0 {
		t.Fatalf("readiness: %+v, %v", readiness, err)
	}
	quantities, err := MetricDayQuantities(ctx, screen.db, "step_count", from, to, "")
	if err != nil || quantities.Bucket != "day" || quantities.Agg != "SUM" {
		t.Fatalf("quantities: %+v, %v", quantities, err)
	}

	// Same values.
	var routeBriefingValue health.BriefingResponse
	if err := json.Unmarshal(routeBriefing, &routeBriefingValue); err != nil {
		t.Fatal(err)
	}
	if canonicalJSON(t, routeBriefingValue) != canonicalJSON(t, briefing) {
		t.Fatalf("briefing differs from the route:\n%s\n%s", canonicalJSON(t, routeBriefingValue), canonicalJSON(t, briefing))
	}
	// The route adds the summary; the screen reader leaves it out and asks for it itself.
	var routeQuantityValue map[string]any
	if err := json.Unmarshal(routeQuantity, &routeQuantityValue); err != nil || routeQuantityValue["summary"] == nil {
		t.Fatalf("route quantity summary: %v, %v", routeQuantityValue["summary"], err)
	}
	delete(routeQuantityValue, "summary")
	for name, pair := range map[string][2]string{
		"today-insights":    {canonicalBody(t, routeToday), canonicalBody(t, []byte(canonicalJSON(t, today)))},
		"readiness-history": {canonicalBody(t, routeReadiness), canonicalBody(t, []byte(canonicalJSON(t, readiness)))},
		"quantities":        {canonicalBody(t, []byte(canonicalJSON(t, routeQuantityValue))), canonicalBody(t, []byte(canonicalJSON(t, quantities)))},
	} {
		if pair[0] != pair[1] {
			t.Fatalf("%s differs from the route:\n%s\n%s", name, pair[0], pair[1])
		}
	}

	// Same effects: the empty cached AI insight starts generation in both.
	if routeBriefingValue.AIInsight != "" || len(routeKicks) != 1 || !slices.Equal(routeKicks, screenKicks) {
		t.Fatalf("AI kicks differ: routes %v, screen %v (cached %q)", routeKicks, screenKicks, routeBriefingValue.AIInsight)
	}
	want, got := routes.journalSet(t), screen.journalSet(t)
	if len(want) == 0 || !slices.Contains(metricsOf(want), "insight_day") || !slices.Contains(metricsOf(want), "today_briefing") {
		t.Fatalf("the routes must journal their decisions and queue the insight_day receipt: %v", want)
	}
	if !slices.Equal(want, got) {
		t.Fatalf("decision journal differs:\nroutes %v\nscreen %v", want, got)
	}
	if routes.savedReadiness(t) != screen.savedReadiness(t) {
		t.Fatal("the saved readiness scores differ")
	}
}

func metricsOf(journal []string) []string {
	var metrics []string
	for _, line := range journal {
		metrics = append(metrics, strings.SplitN(line, "/", 2)[0])
	}
	return metrics
}

// A required read that fails is an error for a screen, while the released
// section page keeps its empty details.
func TestReadSectionPageReportsBriefingError(t *testing.T) {
	f := screenReadsFixture(t)
	ctx := t.Context()
	if page, err := ReadSectionPage(t.Context(), "recovery", "en", f.db); err != nil || page.SectionKey != "recovery" {
		t.Fatalf("healthy read: %+v, %v", page, err)
	}
	if _, err := ReadSectionPage(t.Context(), "nope", "en", f.db); err == nil {
		t.Fatal("an unknown section must be an error")
	}
	// The newest observed day cannot be read: the route says "no data yet", the
	// screen path fails.
	if _, err := f.admin.Exec(ctx, `ALTER TABLE hourly_metrics RENAME TO hourly_metrics_gone`); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSectionPage(t.Context(), "recovery", "en", f.db); err == nil {
		t.Fatal("a failed read of the newest day must be an error")
	}
	if page := f.h.buildSectionPage(t.Context(), "recovery", "en", f.db); page.SectionKey != "recovery" || len(page.Details) != 0 {
		t.Fatalf("the released page keeps answering without details: %+v", page)
	}
	if _, err := f.h.ScreenBriefing(ctx, f.db, f.schema, "en"); err == nil {
		t.Fatal("the screen briefing must fail on a failed read of the newest day")
	}
	if _, err := f.admin.Exec(ctx, `ALTER TABLE hourly_metrics_gone RENAME TO hourly_metrics`); err != nil {
		t.Fatal(err)
	}
	for _, rename := range []string{
		`ALTER TABLE daily_scores RENAME TO daily_scores_gone`,
		`ALTER TABLE metric_points RENAME TO metric_points_gone`,
	} {
		if _, err := f.admin.Exec(ctx, rename); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ReadSectionPage(t.Context(), "recovery", "en", f.db); err == nil {
		t.Fatal("a failed briefing read must be an error")
	}
	released := f.h.buildSectionPage(t.Context(), "recovery", "en", f.db)
	if released.SectionKey != "recovery" || released.Summary != "" || len(released.Details) != 0 {
		t.Fatalf("the released page keeps swallowing the error: %+v", released)
	}
}

// A failed read of the insight revision is an error on the screen path, while
// the route keeps its fallback verdict.
func TestScreenPathReportsInsightRevisionError(t *testing.T) {
	f := screenReadsFixture(t)
	ctx := t.Context()
	// The insight_day receipt cannot be stored; every other journal row can.
	for _, ddl := range []string{
		`CREATE FUNCTION refuse_insight_receipt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			IF NEW.metric = 'insight_day' THEN RAISE EXCEPTION 'insight receipt refused'; END IF; RETURN NEW; END $$`,
		`CREATE TRIGGER refuse_insight_receipt BEFORE INSERT ON hdbt_decision_inputs FOR EACH ROW EXECUTE FUNCTION refuse_insight_receipt()`,
	} {
		if _, err := f.admin.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	f.get(t, "/api/health-briefing?lang=en")
	f.get(t, "/api/today-insights?lang=en")
	if _, err := f.h.ScreenBriefing(ctx, f.db, f.schema, "en"); err == nil {
		t.Fatal("the screen briefing must report a failed insight revision read")
	}
	if _, err := f.h.ScreenTodayInsights(ctx, f.db, f.schema, "en", time.Now()); err == nil {
		t.Fatal("the screen today insight must report a failed insight revision read")
	}
}

func TestMetricDayQuantitiesRejectsBadInput(t *testing.T) {
	f := screenReadsFixture(t)
	for _, c := range []struct{ metric, from, to, agg string }{
		{"", "2026-12-01", "2026-12-07", ""},
		{"step_count", "2026-12-07", "2026-12-01", ""},
		{"step_count", "yesterday", "2026-12-07", ""},
		{"step_count", "2026-12-01", "tomorrow", ""},
		{"step_count", "2026-12-01", "2026-12-07", "AVG"},
	} {
		if _, err := MetricDayQuantities(t.Context(), f.db, c.metric, c.from, c.to, c.agg); err == nil {
			t.Errorf("%+v must be rejected", c)
		}
	}
	for _, agg := range []string{"", "MIN", "MAX"} {
		if _, err := MetricDayQuantities(t.Context(), f.db, "step_count", "2026-12-01", "2026-12-07", agg); err != nil {
			t.Errorf("agg %q: %v", agg, err)
		}
	}
}

// seedNights writes, for every day in from..to, a completed night and episode
// (23:00-06:00 UTC), a heart rate point every 5 minutes and four SDNN points,
// plus the sleep totals the daily scores read. It mirrors the storage package's
// readiness night fixture, so the readiness history scores every day.
func seedNights(t *testing.T, pool *pgxpool.Pool, from, to string) {
	t.Helper()
	ctx := t.Context()
	const epochExpr, startExpr, endExpr = "'e1'", `((day-1)::text||' 23:00:00+00')::timestamptz`, `(day::text||' 06:00:00+00')::timestamptz`
	const days = `with days as (select d::date as day, (d::date - $1::date) as i from generate_series($1::date, $2::date, interval '1 day') d)`
	const keep = "true"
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

		days + `, rec as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select 'sleep_total', day::text||' 00:00:00 +0000','Apple Watch','hr', 7 + (i % 5) * 0.2, 'live','ok', rec.id from days cross join rec`,
		days + `insert into daily_scores(date,sleep_total) select day::text, 7 + (i % 5) * 0.2 from days
		on conflict(date) do update set sleep_total=excluded.sleep_total`,
	}
	for _, q := range stmts {
		if _, err := pool.Exec(ctx, q, from, to); err != nil {
			t.Fatalf("seed nights: %v\n%s", err, q)
		}
	}
	if _, err := pool.Exec(ctx, "analyze"); err != nil {
		t.Fatal(err)
	}
}

// /api/energy-history?granularity=day reads the unified grid over a calendar
// window of `days` days ending today. Released iOS decodes every field as
// non-null, so a day without a grid value, capacity or drain is omitted (never
// 0). A past day's verdict is the grid verdict (its morning against the grid
// bands), not daily_scores.
func TestEnergyHistoryRouteReadsGridCalendarWindow(t *testing.T) {
	f := screenReadsFixture(t)
	today := time.Now().UTC()
	day := func(back int) string { return today.AddDate(0, 0, -back).Format(time.DateOnly) }
	ctx := t.Context()
	// day(1) and day(2): full grid days, morning 80 + 6 = 86, with a stored
	// moderate verdict whatever daily_scores says;
	// day(3): EOD only (no hours: capacity and drain unknown) -> omitted;
	// day(20): full day outside days=14; day(5): daily_scores only -> omitted.
	for _, d := range []string{day(1), day(2), day(20)} {
		for h := 0; h < 24; h++ {
			fl := "'{}'"
			bank := 70
			if h < 6 {
				fl = "'{sleep_pending}'"
			} else {
				bank = 80 - (h - 6)
			}
			if _, err := f.admin.Exec(ctx, `INSERT INTO grid_hourly_composites (date, local_hour, hour_utc, energy_bank, energy_drain, flags, computed_at)
				VALUES ($1,$2,($1::date + make_interval(hours => $2)) AT TIME ZONE 'UTC',$3,$4,`+fl+`, now())`, d, h, bank, h); err != nil {
				t.Fatal(err)
			}
		}
	}
	for d, eod := range map[string]int{day(1): 45, day(2): 50, day(3): 52, day(20): 40} {
		if _, err := f.admin.Exec(ctx, `INSERT INTO grid_daily_composites (date, energy_eod, flags, computed_at) VALUES ($1,$2,'{}', now())`, d, eod); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []struct{ date, verdict string }{{day(1), "active_recovery"}, {day(5), "rest"}, {day(20), "moderate"}} {
		if _, err := f.admin.Exec(ctx, `INSERT INTO daily_scores(date, energy_capacity, energy_eod_current, energy_drain, energy_verdict) VALUES ($1, 80, 10, 20, $2)
			ON CONFLICT(date) DO UPDATE SET energy_verdict=excluded.energy_verdict`, r.date, r.verdict); err != nil {
			t.Fatal(err)
		}
	}
	// The verdicts are the rows the grid pass stores (grid rule 5); the route
	// reads them and ignores daily_scores for past days.
	for _, d := range []string{day(1), day(2), day(20)} {
		if _, err := f.admin.Exec(ctx, `INSERT INTO grid_daily_verdict (date, verdict, reason, morning_capacity, band_mode, band_rest,
			band_recovery, band_push, band_used_days, rule_version, provisional, computed_at)
			VALUES ($1, 'moderate', 'optimal', 86, 'default_warmup', 40, 70, 90, 0, 1, false, now())`, d); err != nil {
			t.Fatal(err)
		}
	}
	want := fmt.Sprintf(`{"granularity":"day","points":[`+
		`{"date":%q,"capacity":86,"current_eod":50,"drain":23,"verdict":"moderate"},`+
		`{"date":%q,"capacity":86,"current_eod":45,"drain":23,"verdict":"moderate"}],"days":14,"from":%q,"to":%q}`+"\n",
		day(2), day(1), day(2), day(1))
	if got := string(f.get(t, "/api/energy-history?days=14")); got != want {
		t.Fatalf("energy-history:\n%s\n%s", got, want)
	}
}

// A strict failure does not skip the route's effects: with a held bank whose
// verdict bands cannot be read and a cold AI cache, the screen briefing returns
// the error, after the same decision-journal inputs, insight_day receipt and AI
// kick as the route.
func TestScreenBriefingFinishesRouteEffectsBeforeReturningError(t *testing.T) {
	routes, screen := screenReadsFixture(t), screenReadsFixture(t)
	ctx := t.Context()
	today := time.Now().UTC().Format(time.DateOnly)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	for _, f := range []screenReadsFixtureEnv{routes, screen} {
		for _, q := range []string{
			`INSERT INTO energy_snapshots (ts_bucket, date, bank, drain_delta, restore_delta, formula_version, flags, components)
				VALUES ('` + yesterday + ` 21:00+00', '` + yesterday + `', 64, 30, 20, 6, '{}', '{}')`,
			`INSERT INTO energy_snapshots (ts_bucket, date, bank, drain_delta, restore_delta, formula_version, flags, components)
				VALUES ('` + today + ` 03:00+00', '` + today + `', 64, 0, 0, 6, '{missing_sleep_input}', '{}')`,
		} {
			if _, err := f.admin.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.db.SaveSettings(map[string]string{"energy.alpha_factor": "1.2"}); err != nil {
			t.Fatal(err)
		}
		// The band calibration cutoff cannot be read: held-energy resolution fails.
		if _, err := f.admin.Exec(ctx, `UPDATE settings SET updated_at = 'not a time' WHERE key = 'energy.alpha_factor'`); err != nil {
			t.Fatal(err)
		}
	}
	var routeKicks, screenKicks int
	routes.h.ensureBriefingAI = func(*storage.DB, storage.AIConfig, string) bool { routeKicks++; return false }
	screen.h.ensureBriefingAI = func(*storage.DB, storage.AIConfig, string) bool { screenKicks++; return false }

	var routed health.BriefingResponse
	if err := json.Unmarshal(routes.get(t, "/api/health-briefing?lang=en"), &routed); err != nil {
		t.Fatal(err)
	}
	if routed.EnergyBank == nil || !slices.Contains(routed.EnergyBank.Flags, "missing_sleep_input") || routed.EnergyBank.ValueDate == "" {
		t.Fatalf("the fixture must hold today's bank and the route must serve the held value: %+v", routed.EnergyBank)
	}
	got, err := screen.h.ScreenBriefing(ctx, screen.db, screen.schema, "en")
	if err == nil || got != nil || !strings.Contains(err.Error(), "held energy value") {
		t.Fatalf("the screen briefing must return the held-energy error: %+v, %v", got, err)
	}
	if routeKicks != 1 || screenKicks != 1 {
		t.Fatalf("AI kicks: route %d, screen %d", routeKicks, screenKicks)
	}
	want, have := routes.journalSet(t), screen.journalSet(t)
	if !slices.Contains(metricsOf(want), "insight_day") || !slices.Equal(want, have) {
		t.Fatalf("decision journal differs after a strict failure:\nroutes %v\nscreen %v", want, have)
	}
}

func TestScreenBriefingHeldEnergyAfterThreeDays(t *testing.T) {
	f := screenReadsFixture(t)
	ctx := t.Context()
	now := time.Now().UTC()
	today := now.Format(time.DateOnly)
	measured := now.AddDate(0, 0, -3).Format(time.DateOnly)
	_, err := f.admin.Exec(ctx, `INSERT INTO energy_snapshots (ts_bucket,date,bank,drain_delta,restore_delta,formula_version,flags,components)
 VALUES (($1::text||' 21:00+00')::timestamptz,$1,64,30,20,6,'{}','{}'),
 (($2::text||' 03:00+00')::timestamptz,$2,47,0,0,6,'{missing_sleep_input,parasympathetic_rebound}','{}')`, measured, today)
	if err != nil {
		t.Fatal(err)
	}
	var route health.BriefingResponse
	if err := json.Unmarshal(f.get(t, "/api/health-briefing?lang=en"), &route); err != nil {
		t.Fatal(err)
	}
	screen, err := f.h.ScreenBriefing(ctx, f.db, f.schema, "en")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []*health.BriefingResponse{&route, screen} {
		if b.EnergyBank == nil || b.EnergyBank.ValueDate != measured || b.EnergyBank.ActionVerdict != health.InsufficientData || b.EnergyBank.VerdictLabel != "Insufficient data" {
			t.Fatalf("expired value: %+v", b.EnergyBank)
		}
		if slices.Contains(b.EnergyBank.Flags, "parasympathetic_rebound") {
			t.Fatal("retired flag escaped archived snapshot")
		}
		if b.TodayGuidance == nil || b.DailyDecision == nil || b.TodayGuidance.Action != b.DailyDecision.Mode {
			t.Fatal("inconsistent daily decision")
		}
		if b.DailyDecision.Mode == health.InsufficientData && b.Verdict != nil && b.Verdict.Action != nil {
			t.Fatal("revived old advice")
		}
	}
}
