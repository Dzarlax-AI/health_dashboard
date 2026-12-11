package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	clientapi "health-receiver/internal/api"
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

// P6: every shared read-only read writes no row and starts no background save
// on a cold cache with a fallback insight revision; the released routes still
// have their effects and answer with the same values.
func TestScreenReadsAreSideEffectFree(t *testing.T) {
	f := screenReadsFixture(t)
	ctx := t.Context()
	now := time.Now()
	to := now.UTC().Format(time.DateOnly)
	from := now.UTC().AddDate(0, 0, -6).Format(time.DateOnly)

	before, startsBefore := f.fingerprint(t), storage.ReadinessSaveStarts()
	briefing, err := f.h.BriefingReadOnly(ctx, f.db, f.schema, "en")
	if err != nil || briefing == nil || briefing.DailyDecision == nil {
		t.Fatalf("briefing: %+v, %v", briefing, err)
	}
	today, err := f.h.TodayInsightsReadOnly(ctx, f.db, f.schema, "en", now)
	if err != nil || today.DailyInsightSnapshot == nil || today.Verdict == nil || today.Verdict.Revision.Source != "fallback" {
		t.Fatalf("today insight: %+v, %v", today, err)
	}
	readiness, err := ReadinessResponseReadOnly(ctx, f.db, 30)
	if err != nil || len(readiness.Points) == 0 {
		t.Fatalf("readiness: %+v, %v", readiness, err)
	}
	quantities, err := MetricDayQuantities(ctx, f.db, "step_count", from, to, "")
	if err != nil || quantities.Bucket != "day" || quantities.Agg != "SUM" || quantities.From != from || quantities.To != to {
		t.Fatalf("quantities: %+v, %v", quantities, err)
	}
	var sections = map[string]SectionPageData{}
	for _, key := range []string{"recovery", "sleep", "activity", "cardio"} {
		page, err := ReadSectionPage(key, "en", f.db)
		if err != nil {
			t.Fatalf("section %s: %v", key, err)
		}
		sections[key] = page
	}
	published, err := f.db.ResolvePublishedEnergyReadOnly(ctx, briefing, "en")
	if err != nil {
		t.Fatal(err)
	}
	if briefing.EnergyBank != nil && (published == nil || published.Value != briefing.EnergyBank.Current) {
		t.Fatalf("a bank that is not held resolves to itself: %+v vs %+v", published, briefing.EnergyBank)
	}
	from14, to14 := f.db.EnergyHistoryWindowFor(ctx, 14)
	if _, err := f.db.EnergyHistoryCalendar(ctx, from14, to14); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // a stray background save would land here

	if got := storage.ReadinessSaveStarts() - startsBefore; got != 0 {
		t.Fatalf("screen reads started %d background readiness saves", got)
	}
	if changed := changedTables(before, f.fingerprint(t)); len(changed) != 0 {
		t.Fatalf("screen reads wrote to %v", changed)
	}

	// The released routes answer with the same values.
	var routeBriefing health.BriefingResponse
	if err := json.Unmarshal(f.get(t, "/api/health-briefing?lang=en"), &routeBriefing); err != nil {
		t.Fatal(err)
	}
	if canonicalJSON(t, routeBriefing) != canonicalJSON(t, briefing) {
		t.Fatalf("briefing differs from the route:\n%s\n%s", canonicalJSON(t, routeBriefing), canonicalJSON(t, briefing))
	}
	routeToday := canonicalBody(t, f.get(t, "/api/today-insights?lang=en"))
	if want := canonicalBody(t, []byte(canonicalJSON(t, today))); routeToday != want {
		t.Fatalf("today insight differs from the route:\n%s\n%s", routeToday, want)
	}
	if got := canonicalBody(t, f.get(t, "/api/readiness-history?days=30")); got != canonicalBody(t, []byte(canonicalJSON(t, readiness))) {
		t.Fatalf("readiness differs from the route:\n%s\n%s", got, canonicalJSON(t, readiness))
	}
	if got := canonicalBody(t, f.get(t, "/api/metrics/data?metric=step_count&bucket=day&view=quantity&from="+from+"&to="+to)); got != canonicalBody(t, []byte(canonicalJSON(t, quantities))) {
		t.Fatalf("quantities differ from the route:\n%s\n%s", got, canonicalJSON(t, quantities))
	}
	for key, page := range sections {
		var route clientapi.SectionResponse
		if err := json.Unmarshal(f.get(t, "/api/section/"+key+"?lang=en"), &route); err != nil {
			t.Fatal(err)
		}
		if route.Summary != page.Summary || len(route.Details) != len(page.Details) {
			t.Fatalf("section %s differs from the route: %+v vs %+v", key, route, page)
		}
	}

	// The released routes keep their effects: a fallback revision queues its
	// insight receipt (that is what starts generation), a cold readiness cache
	// starts the background save, and the briefing journals its decisions.
	var receipts, journals int
	if err := f.admin.QueryRow(ctx, `SELECT count(*) FROM hdbt_decision_inputs WHERE metric='insight_day'`).Scan(&receipts); err != nil || receipts == 0 {
		t.Fatalf("the released today-insights route must queue the insight_day receipt: %d, %v", receipts, err)
	}
	if err := f.admin.QueryRow(ctx, `SELECT count(*) FROM hdbt_decision_inputs WHERE metric IN ('readiness','today_briefing','today_decision')`).Scan(&journals); err != nil || journals == 0 {
		t.Fatalf("the released briefing must journal its decisions: %d, %v", journals, err)
	}
	if storage.ReadinessSaveStarts()-startsBefore == 0 {
		t.Fatal("the released readiness-history route must start its background save")
	}
}

// A required read that fails is an error for a screen, while the released
// section page keeps its empty details.
func TestReadSectionPageReportsBriefingError(t *testing.T) {
	f := screenReadsFixture(t)
	ctx := t.Context()
	if page, err := ReadSectionPage("recovery", "en", f.db); err != nil || page.SectionKey != "recovery" {
		t.Fatalf("healthy read: %+v, %v", page, err)
	}
	if _, err := ReadSectionPage("nope", "en", f.db); err == nil {
		t.Fatal("an unknown section must be an error")
	}
	for _, rename := range []string{
		`ALTER TABLE daily_scores RENAME TO daily_scores_gone`,
		`ALTER TABLE metric_points RENAME TO metric_points_gone`,
	} {
		if _, err := f.admin.Exec(ctx, rename); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ReadSectionPage("recovery", "en", f.db); err == nil {
		t.Fatal("a failed briefing read must be an error")
	}
	released := f.h.buildSectionPage("recovery", "en", f.db)
	if released.SectionKey != "recovery" || released.Summary != "" || len(released.Details) != 0 {
		t.Fatalf("the released page keeps swallowing the error: %+v", released)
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

// /api/energy-history keeps its row-count selection and its serialization: a
// stored NULL is served as 0, rows 20 days apart both appear for days=14, and the
// body is the exact one the route served before the calendar mode existed.
func TestEnergyHistoryRouteKeepsRowModeBytes(t *testing.T) {
	f := screenReadsFixture(t)
	today := time.Now().UTC()
	day := func(back int) string { return today.AddDate(0, 0, -back).Format(time.DateOnly) }
	for _, r := range []struct {
		date    string
		eod     any
		verdict any
	}{{day(21), 60, "moderate"}, {day(3), nil, "rest"}, {day(2), 0, "rest"}, {day(1), 45, "active_recovery"}, {day(5), 33, nil}} {
		if _, err := f.admin.Exec(t.Context(), `INSERT INTO daily_scores(date, energy_capacity, energy_eod_current, energy_drain, energy_verdict) VALUES ($1, 80, $2, 20, $3)
			ON CONFLICT(date) DO UPDATE SET energy_capacity=80, energy_eod_current=excluded.energy_eod_current, energy_drain=20, energy_verdict=excluded.energy_verdict`, r.date, r.eod, r.verdict); err != nil {
			t.Fatal(err)
		}
	}
	want := fmt.Sprintf(`{"granularity":"day","points":[`+
		`{"date":%q,"capacity":80,"current_eod":60,"drain":20,"verdict":"moderate"},`+
		`{"date":%q,"capacity":80,"current_eod":0,"drain":20,"verdict":"rest"},`+
		`{"date":%q,"capacity":80,"current_eod":0,"drain":20,"verdict":"rest"},`+
		`{"date":%q,"capacity":80,"current_eod":45,"drain":20,"verdict":"active_recovery"}],"days":14,"from":%q,"to":%q}`+"\n",
		day(21), day(3), day(2), day(1), day(21), day(1))
	if got := string(f.get(t, "/api/energy-history?days=14")); got != want {
		t.Fatalf("energy-history changed:\n%s\n%s", got, want)
	}
}
