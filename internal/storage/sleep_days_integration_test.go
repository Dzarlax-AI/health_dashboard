package storage

import (
	"math"
	"testing"
)

// The sleep of a day comes from the one device its night is read from: the night as
// the device nights count it, every other sleep of that device as a nap, each moment
// once. The total the phone sent and the other device's stages never mix in.
func TestSleepDaysFollowTheLeadingDevice(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := t.Context()
	seedV5Fixture(t, db, today, 12, 0)
	gridExec(t, db, `insert into settings(key,value) values('timezone','UTC') on conflict (key) do update set value=excluded.value`)
	from := gridDay(today, 11)
	const point = `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id) select p.*, (select min(id) from health_records) from (`
	night := func(d string) {
		gridExec(t, db, `delete from metric_points where source='Apple Watch' and metric_name like 'sleep_%'
			and date between (($1::date-1)::text||' 12') and ($1||' 12')`, d)
	}
	stages := func(d, source, rows string) {
		t.Helper()
		gridExec(t, db, point+`select m, ($1::date+shift)::text||' '||at||' +0000', $2::text, 'hr', h, 'live', 'ok' from (values `+rows+`) v(m,shift,at,h)) p`, d, source)
	}
	// A nap, a sliver of sleep after it, and stages that overlap each other and time awake.
	napped := gridDay(today, 4)
	night(napped)
	stages(napped, "Apple Watch", `('sleep_deep',-1,'23:00:01',1.0),('sleep_core',-1,'23:30:01',3.5),('sleep_awake',0,'02:00:01',0.5),
		('sleep_rem',0,'03:00:01',3.0),('sleep_unspecified',0,'15:00:00',1.5),('sleep_core',0,'20:00:00',0.02)`)
	// The phone's own total and a ring's nap of that day are not the watch's.
	stages(napped, "Apple Watch", `('sleep_total',0,'00:00:00',3.0)`)
	stages(napped, "RingConn", `('sleep_unspecified',0,'17:00:00',2.0)`)
	// Without stages there is no row and the sent total stays.
	bare := gridDay(today, 6)
	night(bare)
	stages(bare, "Apple Watch", `('sleep_total',0,'00:00:00',6.5)`)

	if err := db.refreshDeviceNights(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	days, err := db.sleepDays(ctx, from, today)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := days[bare]; ok {
		t.Fatalf("a night without stages has a row: %+v", days[bare])
	}
	ptrOf := func(v float64) *float64 { return &v }
	near := func(v *float64, want float64) bool { return v != nil && math.Abs(*v-want) < 0.001 }
	d := days[napped]
	// 23:00-06:00 less half an hour awake; deep wins 23:00-00:00, core has the rest up to 03:00.
	if d.Source != "Apple Watch" || !near(&d.Night, 6.5) || !near(&d.Nap, 1.5) || !near(&d.Total, 8) ||
		!near(d.Deep, 1) || !near(d.REM, 3) || !near(d.Core, 2.5) || !near(d.Unspecified, 1.5) || !near(d.Awake, 0.5) {
		t.Fatalf("day with a nap: %+v", d)
	}
	var off int
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_sleep_days g join grid_device_nights n on n.date=g.date and n.source=g.source and n.channel='sleep'
		where g.night_hours <> n.value or abs(coalesce(deep_hours,0)+coalesce(rem_hours,0)+coalesce(core_hours,0)+coalesce(unspecified_hours,0)-total_hours) > 0.002`).Scan(&off); err != nil {
		t.Fatal(err)
	}
	if off != 0 {
		t.Fatalf("%d of %d days disagree with their night", off, len(days))
	}

	// A night broken by an hour and a half has no value of its own; its evening half is
	// part of the next day, never a nap of the day it began on.
	broken, eve := gridDay(today, 2), gridDay(today, 3)
	night(broken)
	stages(broken, "Apple Watch", `('sleep_core',-1,'21:00:01',1.5),('sleep_core',0,'00:00:01',6.0)`)
	if err := db.refreshRecentDeviceNights(ctx, broken); err != nil {
		t.Fatal(err)
	}
	if days, err = db.sleepDays(ctx, eve, broken); err != nil || days[eve].Nap != 0 {
		t.Fatalf("evening half of a broken night: %+v %v", days, err)
	}
	// Falling asleep before midnight looks like a nap until the night arrives; then the
	// day before is written again.
	gridExec(t, db, `update grid_sleep_days set nap_hours=1, total_hours=total_hours+1 where date=$1`, napped)
	if err := db.refreshRecentDeviceNights(ctx, eve); err != nil {
		t.Fatal(err)
	}
	if days, err = db.sleepDays(ctx, napped, napped); err != nil || !near(ptrOf(days[napped].Nap), 1.5) {
		t.Fatalf("the day before a new night kept its old row: %+v %v", days, err)
	}

	// Every reader of sleep hours serves that row; the bare night keeps what was sent.
	gridExec(t, db, `insert into daily_scores(date,sleep_total,sleep_deep,sleep_awake,calories) values ($1,3,3,0.1,400),($2,6.5,null,null,400)
		on conflict (date) do update set sleep_total=excluded.sleep_total, sleep_deep=excluded.sleep_deep, sleep_awake=excluded.sleep_awake, calories=excluded.calories`, napped, bare)
	inputs, err := db.loadDailyEnergyInputs(ctx, from, today)
	if err != nil {
		t.Fatal(err)
	}
	if in := inputs[napped]; !near(in.SleepTotal, 8) || !near(in.SleepDeep, 1) || !near(in.SleepAwake, 0.5) || !near(in.ActiveKcal, 400) {
		t.Fatalf("energy inputs: %+v", in)
	}
	if in := inputs[bare]; !near(in.SleepTotal, 6.5) || in.SleepDeep != nil {
		t.Fatalf("energy inputs without stages: %+v", in)
	}
	for metric, want := range map[string]float64{"sleep_total": 8, "sleep_rem": 3, "nap_total": 1.5, "night_sleep_total": 6.5} {
		points, err := db.MetricDataForContractContext(ctx, metric, napped, napped+" 23:59:59", "day", "SUM", false)
		if err != nil || len(points) != 1 || !near(&points[0].Qty, want) {
			t.Fatalf("%s series: %+v %v", metric, points, err)
		}
	}
	// The whole history (no start) serves the same day; an extremum stays one of the observations.
	all, err := db.MetricDataForContractContext(ctx, "sleep_total", "", napped+" 23:59:59", "day", "SUM", false)
	if err != nil || len(all) == 0 || all[len(all)-1].Date != napped || !near(&all[len(all)-1].Qty, 8) {
		t.Fatalf("whole history: %+v %v", all, err)
	}
	extremum, err := db.MetricDataForContractContext(ctx, "sleep_total", napped, napped+" 23:59:59", "day", "MAX", false)
	if err != nil || (len(extremum) == 1 && near(&extremum[0].Max, 8)) {
		t.Fatalf("observation extremum: %+v %v", extremum, err)
	}
	sources, err := db.SleepNightSources(ctx, napped, napped+" 23:59:59")
	if err != nil || sources[napped].Source != "Apple Watch" || !near(sources[napped].Core, 2.5) {
		t.Fatalf("night source: %+v %v", sources[napped], err)
	}
}
