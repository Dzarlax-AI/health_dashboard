package storage

import (
	"testing"

	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

// insight_day/5 (science audit 4.B): resting_hr and hrv are the night values of the readiness night
// series, one per wake date, never the daily Apple resting heart rate or the calendar-day HRV mean.

func nightSeriesPoint(pts []insight.Point, date string) *insight.Point {
	for i := range pts {
		if pts[i].Date == date {
			return &pts[i]
		}
	}
	return nil
}

func collectNightInputs(t *testing.T, db *DB) (*insight.Inputs, *NightSeries, string) {
	t.Helper()
	ctx := t.Context()
	today := db.TodayContext(ctx)
	in, err := db.CollectInsightDayInputs(ctx, &health.BriefingResponse{Date: today, DailyDecision: &health.DailyDecision{ID: "d", Mode: "moderate"}})
	if err != nil || in == nil {
		t.Fatalf("collect: %v %v", in, err)
	}
	series, err := db.NightSeriesContext(ctx, subtractDays(today, insightDayWindowDays-1), today)
	if err != nil {
		t.Fatal(err)
	}
	return in, series, today
}

func TestInsightDaySeriesAreNightValuesNotDailyMeans(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	today := db.TodayContext(ctx)
	seedV5Fixture(t, db, today, 40, 0)
	// The daily columns hold values no night has: they must never reach the series.
	if _, err := db.pool.Exec(ctx, `update daily_scores set rhr_avg = 99, hrv_avg = 199`); err != nil {
		t.Fatal(err)
	}
	in, series, today := collectNightInputs(t, db)
	for _, c := range []struct{ key, channel string }{{"resting_hr", health.NightChannelHR}, {"hrv", health.NightChannelHRV}} {
		pts := in.Series[c.key]
		if len(pts) < 30 {
			t.Fatalf("%s: %d points", c.key, len(pts))
		}
		for _, p := range pts {
			o := series.Observation(p.Date, c.channel)
			if o == nil || o.Value != p.Value || p.Value == 99 || p.Value == 199 {
				t.Fatalf("%s %s: point %v, night %+v", c.key, p.Date, p.Value, o)
			}
		}
		if got, want := nightSeriesPoint(pts, today), series.Observation(today, c.channel); got == nil || want == nil || got.Value != want.Value {
			t.Fatalf("%s today: tile value %v is not the night of today %+v", c.key, got, want)
		}
	}
	if len(in.Provisional) != 0 {
		t.Fatalf("a committed night is not provisional: %v", in.Provisional)
	}
}

// The night of today before the noon commitment is listed as provisional and its value is still the
// night value (the tile shows it as preliminary).
func TestInsightDayProvisionalNightIsListed(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	today := db.TodayContext(ctx)
	seedV5Fixture(t, db, today, 40, 0)
	for _, q := range []string{
		`delete from completed_sleep_episode where wake_date = '` + today + `'`,
		`update completed_night_sleep set capture_completeness = 'partial', finalization_state = 'provisional',
			claim_eligibility = 'ineligible' where wake_date = '` + today + `'`,
		`with rec as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select m, to_char(d + t, 'YYYY-MM-DD HH24:MI:SS') || ' +0000', 'Apple Watch', 'hr', q, 'live', 'ok', rec.id from rec cross join (values
			('sleep_core', date '` + today + `' - 1, time '23:00', 3.0::real), ('sleep_deep', date '` + today + `', time '02:00', 1.0),
			('sleep_core', date '` + today + `', time '03:00', 3.0)) v(m, d, t, q)`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	in, series, today := collectNightInputs(t, db)
	o := series.Observation(today, health.NightChannelHR)
	if o == nil || !o.Provisional {
		t.Skipf("fixture gives no provisional night: %+v", o)
	}
	found := false
	for _, k := range in.Provisional {
		found = found || k == "resting_hr"
	}
	if p := nightSeriesPoint(in.Series["resting_hr"], today); !found || p == nil || p.Value != o.Value {
		t.Fatalf("provisional %v, point %v, night %+v", in.Provisional, p, o)
	}
}

// No night today: no point of today and no daily fallback; the earlier nights stay, so the tile shows
// the latest night value with its date.
func TestInsightDayNoNightTodayLeavesNoPoint(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	today := db.TodayContext(ctx)
	seedV5Fixture(t, db, subtractDays(today, 1), 40, 0)
	if _, err := db.pool.Exec(ctx, `insert into daily_scores(date, rhr_avg, hrv_avg) values($1, 99, 199)
		on conflict(date) do update set rhr_avg = 99, hrv_avg = 199`, today); err != nil {
		t.Fatal(err)
	}
	in, _, today := collectNightInputs(t, db)
	for _, key := range []string{"resting_hr", "hrv"} {
		pts := in.Series[key]
		if nightSeriesPoint(pts, today) != nil {
			t.Fatalf("%s: no night today, yet a point of today: %v", key, pts)
		}
		if last := pts[len(pts)-1]; last.Date != subtractDays(today, 1) || last.Value == 99 || last.Value == 199 {
			t.Fatalf("%s: latest point %+v", key, last)
		}
	}
}

// insight_day/7: the receipt carries, for resting_hr and hrv and the tile days D, D-1 and D-2, exactly the
// readiness night baseline (NightSeries.Baseline, health.BuildNightBaseline) of that wake date, reduced to
// readiness's mean/SD estimator.
func TestInsightDayReceiptCarriesReadinessNightBaseline(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	today := db.TodayContext(ctx)
	seedV5Fixture(t, db, today, 40, 0)
	in, _, today := collectNightInputs(t, db)
	// the readiness series over the readiness lookback (not the receipt window) gives the same baseline
	ref, err := db.NightSeriesContext(ctx, subtractDays(today, nightSeriesLookbackDays), today)
	if err != nil {
		t.Fatal(err)
	}
	for key, channel := range insight.NightBaselineKeys {
		days := in.NightBaselines[key]
		if len(days) != insight.NightBaselineDays {
			t.Fatalf("%s: %d baseline days", key, len(days))
		}
		for age := 0; age < insight.NightBaselineDays; age++ {
			date := subtractDays(today, age)
			got, want := days[date], insight.NightBaselineFrom(ref.Baseline(date, channel))
			if got.Reason != "" || got.Center == nil || got.Spread == nil || got.N < 7 {
				t.Fatalf("%s %s: unusable baseline %+v", key, date, got)
			}
			if got.N != want.N || *got.Center != *want.Center || *got.Spread != *want.Spread || got.Cohort != want.Cohort || got.Scale != want.Scale {
				t.Fatalf("%s %s: receipt baseline %+v, readiness baseline %+v", key, date, got, want)
			}
		}
	}
}
