package storage

import (
	"context"
	"math"
	"testing"

	"health-receiver/internal/health"
)

// A watch and a ring on the same days read different numbers. Every reader of a
// metric and day gets the same one of them, before and after the cache has it.
func TestEveryReaderTakesOneDayValue(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	seedV5Fixture(t, db, today, 14, 0)
	from := gridDay(today, 13)
	const days = `with days as (select d::date as day from generate_series($1::date, $2::date, interval '1 day') d) `
	const point = `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id) select p.*, (select min(id) from health_records) from (`
	const at = `to_char(ts,'YYYY-MM-DD HH24:MI:SS')||' +0000'`
	for _, q := range []string{
		// The ring sleeps the same hours with another heart rate, HRV, breathing and SpO2.
		days + `insert into night_sleep_coverage_commitments(wake_date,source,metric_date,source_epoch,capture_completeness,
			coverage_generation,covered_interval_start,covered_interval_end,observed_at,input_hash)
			select day::text,'RingConn',day::text||' 00:00:00 +0000','e1','complete','g',
			((day-1)::text||' 12:00:00+00')::timestamptz,(day::text||' 12:00:00+00')::timestamptz,now(),'h' from days`,
		days + point + `select 'sleep_core', (day-1)::text||' 23:00:01 +0000','RingConn','hr',7,'live','ok' from days) p`,
		days + point + `select 'heart_rate', ` + at + `, 'RingConn','count/min',45,'live','ok'
			from days cross join lateral generate_series((day-1)+time '23:05', day+time '05:55', interval '5 minutes') ts) p`,
		days + point + `select 'heart_rate_variability', ` + at + `, 'RingConn','ms',80,'live','ok'
			from days cross join lateral generate_series((day-1)+time '23:30', day+time '05:30', interval '1 hour') ts) p`,
		days + point + `select v.m, day::text||' '||v.clock||' +0000', v.source, v.units, v.qty, 'live', 'ok' from days cross join (values
			('blood_oxygen_saturation','03:00:00','Apple Watch','%',95), ('blood_oxygen_saturation','03:00:00','RingConn','%',91),
			('respiratory_rate','03:00:00','Apple Watch','count/min',14), ('respiratory_rate','03:00:00','RingConn','count/min',19),
			('resting_heart_rate','12:00:00','Apple Watch','count/min',61), ('resting_heart_rate','13:00:00','Apple Watch','count/min',63),
			('resting_heart_rate','12:00:00','RingConn','count/min',50),
			('heart_rate_variability','12:00:00','Apple Watch','ms',44), ('heart_rate_variability','12:00:00','RingConn','ms',90),
			('blood_oxygen_saturation','12:00:00','Apple Watch','%',97), ('blood_oxygen_saturation','12:00:00','RingConn','%',92),
			('respiratory_rate','12:00:00','Apple Watch','count/min',15), ('respiratory_rate','12:00:00','RingConn','count/min',18),
			('step_count','12:00:00','Apple Watch','count',3000), ('step_count','12:00:00','RingConn','count',7000),
			('active_energy','12:00:00','Apple Watch','kcal',200), ('active_energy','12:00:00','RingConn','kcal',900),
			('apple_exercise_time','12:00:00','Apple Watch','min',20), ('apple_exercise_time','12:00:00','RingConn','min',90)
		) v(m,clock,source,units,qty)) p`,
	} {
		gridExec(t, db, q, from, today)
	}
	analyzeV5(t, db)

	// Before the cache has the day, the fresh readers already answer.
	before := db.freshDayFromRaw(today)
	if before == nil || before.rhr == nil || before.hrv == nil || before.spo2 == nil || before.resp == nil || before.steps == nil || before.cal == nil || before.ex == nil {
		t.Fatalf("fresh day: %+v", before)
	}
	var dates []string
	for d := from; d <= today; d = gridDay(d, -1) {
		dates = append(dates, d)
	}
	if err := db.UpsertRecentCache(dates, false); err != nil {
		t.Fatal(err)
	}
	if err := db.refreshDeviceNights(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	if err := db.rebuildGridRange(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	if err := db.refreshDashboardSnapshot(ctx); err != nil {
		t.Fatal(err)
	}

	same := func(metric, reader string, got *float64, want float64) {
		t.Helper()
		if got == nil || math.Abs(*got-want) > 1e-4 {
			v := math.NaN()
			if got != nil {
				v = *got
			}
			t.Errorf("%s: %s = %v, want %v", metric, reader, v, want)
		}
	}
	onDate := func(points []DataPoint) *float64 {
		for _, p := range points {
			if p.Date == today {
				return &p.Qty
			}
		}
		return nil
	}
	latest, err := db.GetLatestMetricValues()
	if err != nil {
		t.Fatal(err)
	}
	dashboard, err := db.GetDashboard()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := db.readFreshRange(ctx, from, today)
	if err != nil {
		t.Fatal(err)
	}
	// The usual sleep of an earlier night: both windows carry it with its date.
	if _, err := db.pool.Exec(ctx, `insert into grid_sleep_days (date, source, method, night_hours, nap_hours, total_hours, usual_hours, over_at, provisional, rule_version, computed_at)
		values ($1, 'Fixture Watch', 'stages', 7, 0, 7, 7.25, now(), false, $2, now())
		on conflict (date) do update set usual_hours = 7.25`, subtractDays(today, 2), sleepDaysRuleVersion); err != nil {
		t.Fatal(err)
	}
	cached, window, cold := db.rawMetricsFromDailyScoresAt(today, false), db.rawMetricsFromDailyScoresAt(today, true), db.rawMetricsFromPoints(today)
	after := db.freshDayFromRaw(today)
	for reader, raw := range map[string]*health.RawMetrics{"cached": cached, "window": window, "cold": cold} {
		if raw.SleepUsual[subtractDays(today, 2)] != 7.25 {
			t.Errorf("%s briefing has no usual sleep of an earlier night: %v", reader, raw.SleepUsual)
		}
	}

	for _, m := range []struct {
		metric, column, agg string
		want                float64
		fresh               func(*dayRow) *float64
		briefing            func(health.DailyHealthMetrics) *float64
	}{
		{"resting_heart_rate", "rhr_avg", "AVG", 62, func(r *dayRow) *float64 { return r.rhr }, func(d health.DailyHealthMetrics) *float64 { return d.RHR }},
		// The watch's day: the mean of its hours, four at night and one at noon.
		{"heart_rate_variability", "hrv_avg", "AVG", 0, func(r *dayRow) *float64 { return r.hrv }, func(d health.DailyHealthMetrics) *float64 { return d.HRV }},
		{"blood_oxygen_saturation", "spo2_avg", "AVG", 96, func(r *dayRow) *float64 { return r.spo2 }, func(d health.DailyHealthMetrics) *float64 { return d.SpO2 }},
		{"respiratory_rate", "resp_avg", "AVG", 14.5, func(r *dayRow) *float64 { return r.resp }, func(d health.DailyHealthMetrics) *float64 { return d.Resp }},
		{"step_count", "steps", "SUM", 3000, func(r *dayRow) *float64 { return r.steps }, func(d health.DailyHealthMetrics) *float64 { return d.Steps }},
		{"active_energy", "calories", "SUM", 200, func(r *dayRow) *float64 { return r.cal }, func(d health.DailyHealthMetrics) *float64 { return d.Calories }},
		{"apple_exercise_time", "exercise_min", "SUM", 20, func(r *dayRow) *float64 { return r.ex }, func(d health.DailyHealthMetrics) *float64 { return d.Exercise }},
	} {
		var column float64
		if err := db.pool.QueryRow(ctx, `select `+m.column+`::float8 from daily_scores where date=$1`, today).Scan(&column); err != nil {
			t.Fatal(err)
		}
		want := m.want
		if want == 0 {
			if err := db.pool.QueryRow(ctx, `select avg(avg_val)::real::float8 from hourly_metrics
				where metric_name=$1 and source='Apple Watch' and substring(hour,1,10)=$2`, m.metric, today).Scan(&want); err != nil {
				t.Fatal(err)
			}
		}
		same(m.metric, "daily cache", &column, want)
		// The chart, which MCP metric data reads too, and the legacy chart.
		chart, err := db.MetricDataForContract(m.metric, today, today+" 23:59:59", "day", m.agg, false)
		if err != nil {
			t.Fatal(err)
		}
		same(m.metric, "chart", onDate(chart), want)
		legacy, err := db.MetricDataForContract(m.metric, today, today+" 23:59:59", "day", m.agg, true)
		if err != nil {
			t.Fatal(err)
		}
		same(m.metric, "legacy chart", onDate(legacy), want)
		var found *float64
		for _, v := range latest {
			if v.Metric == m.metric && v.Date == today {
				found = &v.Value
			}
		}
		same(m.metric, "latest value", found, want)
		var card *float64
		for _, c := range dashboard.Cards {
			if c.Metric == m.metric && c.Date == today {
				card = &c.Value
			}
		}
		same(m.metric, "dashboard card", card, want)
		same(m.metric, "fresh before the cache", m.fresh(before), want)
		same(m.metric, "fresh", m.fresh(after), want)
		same(m.metric, "grid input", m.fresh(stored[today]), want)
		same(m.metric, "cached briefing", m.briefing(cached.Daily[0]), want)
		same(m.metric, "briefing", m.briefing(window.Daily[0]), want)
		same(m.metric, "cold briefing", m.briefing(cold.Daily[0]), want)
	}
	same("resting_heart_rate", "briefing series", &window.RHR[0], 62)

	// The night: the tile, its chart, the briefing and the grid read the night of one device.
	inputs, err := db.CollectInsightDayInputs(ctx, &health.BriefingResponse{Date: today, DailyDecision: &health.DailyDecision{}})
	if err != nil {
		t.Fatal(err)
	}
	var gridHR, gridHRV float64
	if err := db.pool.QueryRow(ctx, `select (night#>>'{HR,Value}')::float8, (night#>>'{HRV,Value}')::float8 from grid_daily_nights where date=$1`, today).
		Scan(&gridHR, &gridHRV); err != nil {
		t.Fatal(err)
	}
	for _, n := range []struct {
		key      string
		briefing []health.NightValue
		grid     float64
	}{{"resting_hr", window.NightHR, gridHR}, {"hrv", window.NightHRV, gridHRV}} {
		series, err := db.MonitorSeries(ctx, n.key, from, today)
		if err != nil || len(series) == 0 || series[len(series)-1].Date != today || len(n.briefing) == 0 {
			t.Fatalf("%s: series %+v %v, briefing %+v", n.key, series, err, n.briefing)
		}
		want := series[len(series)-1].Value
		tile := inputs.Series[n.key]
		if len(tile) == 0 || tile[len(tile)-1].Date != today {
			t.Fatalf("%s: tile %+v", n.key, tile)
		}
		same(n.key, "tile", &tile[len(tile)-1].Value, want)
		same(n.key, "night briefing", &n.briefing[0].Value, want)
		same(n.key, "grid night", &n.grid, want)
		if n.key == "resting_hr" && (want < 45 || want > 60 || want == 62) {
			t.Errorf("night heart rate chart = %v, want the night's, not the day's resting heart rate", want)
		}
	}
	for _, key := range []string{"spo2", "respiratory_rate"} {
		series, err := db.MonitorSeries(ctx, key, from, today)
		if err != nil || len(series) == 0 || series[len(series)-1].Date != today {
			t.Fatalf("%s: series %+v %v", key, series, err)
		}
		var tile *float64
		for _, p := range inputs.NightPoints[key] {
			if p.Date == today {
				tile = &p.Value
			}
		}
		same(key, "tile", tile, series[len(series)-1].Value)
	}
}
