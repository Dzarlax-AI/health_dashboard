package storage

import (
	"context"
	"math"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func TestOneDeviceKeepsTheLatestNightsDevice(t *testing.T) {
	nights := []deviceVital{
		{Date: "2026-03-01", Source: "Watch", Value: 15, Picked: true}, {Date: "2026-03-01", Source: "Ring", Value: 18, Picked: false},
		{Date: "2026-03-02", Source: "Ring", Value: 18.5, Picked: true},
		{Date: "2026-03-03", Source: "Ring", Value: 18.1, Picked: true}, {Date: "2026-03-03", Source: "Watch", Value: 15.2, Picked: false},
	}
	got := oneDevice(nights)
	if len(got) != 3 || got[0].Value != 18 || got[1].Value != 18.5 || got[2].Value != 18.1 {
		t.Fatalf("nights of the ring: %+v", got)
	}
	if got = oneDevice(nights[:2]); len(got) != 1 || got[0].Value != 15 {
		t.Fatalf("nights of the watch: %+v", got)
	}
	if got = oneDevice(nil); got != nil {
		t.Fatalf("no nights: %+v", got)
	}
}

// A change of device is not a shift of the person: every vital of a receipt and
// every resting heart rate of a briefing window comes from one device.
func TestVitalsAreReadFromOneDevice(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const first, last, change = "2026-01-01", "2026-03-10", "2026-03-06"
	const v = `insert into grid_device_nights (date, channel, source, epoch, value, n, provisional, rule_version, computed_at)
		select to_char(d,'YYYY-MM-DD'), $1, $2, 'e1', $3::float8, 30, false, $6, now()
		from generate_series($4::date, $5::date, interval '1 day') d`
	for _, s := range []struct {
		channel, source string
		value           float64
		from, to        string
	}{
		{"hr", "Apple Watch", 60, first, "2026-03-05"}, {"hrv", "Apple Watch", 40, first, "2026-03-05"}, {"sleep", "Apple Watch", 7, first, "2026-03-05"},
		{"resp", "Apple Watch", 15, first, "2026-03-05"}, {"wrist", "Apple Watch", 36, first, "2026-03-05"},
		{"hr", "RingConn", 50, "2026-02-20", last}, {"sleep", "RingConn", 7, "2026-02-20", last}, {"resp", "RingConn", 19, "2026-02-20", last},
	} {
		gridExec(t, db, v, s.channel, s.source, s.value, s.from, s.to, deviceNightsRuleVersion)
	}
	rebuildLead(t, db, first, last)

	vitals, ok, err := db.deviceVitals(ctx, "2026-01-25", last, nightChannelResp, nightChannelWrist)
	if err != nil || !ok {
		t.Fatalf("device vitals: %v %v", ok, err)
	}
	resp := oneDevice(vitals[nightChannelResp])
	if len(resp) != 19 {
		t.Fatalf("ring nights %d, want the 19 it recorded, those the watch led included", len(resp))
	}
	for _, n := range resp {
		if n.Source != "RingConn" || n.Value != 19 {
			t.Fatalf("breathing of another device: %+v", n)
		}
	}
	// The ring has no temperature: the watch's own nights stay, nothing is mixed in.
	if wrist := oneDevice(vitals[nightChannelWrist]); len(wrist) != 40 || wrist[39].Date != "2026-03-05" {
		t.Fatalf("temperature nights: %d", len(wrist))
	}

	series, err := db.MonitorSeries(ctx, "respiratory_rate", "2026-03-04", last)
	if err != nil || len(series) != 7 || series[0].Value != 15 || series[6].Value != 19 {
		t.Fatalf("history shows the device each night is read from: %+v %v", series, err)
	}

	gridExec(t, db, `insert into hourly_metrics(metric_name,hour,source,avg_val,min_val,max_val,sample_count)
		select 'resting_heart_rate', to_char(d,'YYYY-MM-DD')||' 03', s, q, q, q, 1
		from generate_series('2026-02-01'::date, $1::date, interval '1 day') d
		cross join (values ('Apple Watch', 63::float8), ('RingConn', 48)) x(s, q)
		where case when s = 'RingConn' then d >= '2026-02-20' else d < $2::date end`, last, change)
	if _, err := db.pool.Exec(ctx, deviceRestingHRSQL, "2026-02-01", last, last, deviceNightsRuleVersion); err != nil {
		t.Fatal(err)
	}
	served := 63.0
	rows := []dailyScoreRow{{date: last}, {date: "2026-03-07"}, {date: "2026-03-05", rhr: &served}, {date: "2026-02-25", rhr: &served}, {date: "2026-02-01", rhr: &served}}
	if err := db.oneDeviceRestingHR(ctx, rows); err != nil {
		t.Fatal(err)
	}
	if rows[4].rhr != nil {
		t.Fatalf("a day the ring did not measure shows another device: %v", *rows[4].rhr)
	}
	for _, r := range rows[:4] {
		if r.rhr == nil || *r.rhr != 48 {
			t.Fatalf("%s: resting heart rate %v, want the ring's 48", r.date, r.rhr)
		}
	}
	// The device pass has not stored a day of the window, an old one or the latest: nothing is replaced or cleared.
	for _, unstored := range [][2]string{{last, "2026-01-20"}, {addDaysText(last, 1), "2026-03-05"}} {
		rows = []dailyScoreRow{{date: unstored[0], rhr: &served}, {date: "2026-02-25", rhr: &served}, {date: unstored[1], rhr: &served}}
		if err := db.oneDeviceRestingHR(ctx, rows); err != nil || rows[0].rhr != &served || rows[1].rhr != &served || rows[2].rhr != &served {
			t.Fatalf("a window with a day of an unknown device changed: %+v %v", rows, err)
		}
	}
	gridExec(t, db, `delete from grid_device_nights where channel='rhr' and source='RingConn'`)
	rows = []dailyScoreRow{{date: "2026-03-05", rhr: &served}, {date: "2026-02-01", rhr: &served}}
	if err := db.oneDeviceRestingHR(ctx, rows); err != nil || rows[0].rhr != &served || rows[1].rhr != &served {
		t.Fatalf("a window of one device changed: %+v %v", rows, err)
	}
}

// The phone sends the episodes of the longest sleeper; the balance counts the time
// asleep of the device the night is read from, naps included and time awake left out.
func TestSleepBalanceCountsTheLeadingDevice(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const first, last = "2026-01-01", "2026-03-10"
	gridExec(t, db, `insert into grid_device_nights (date, channel, source, epoch, value, n, provisional, rule_version, computed_at)
		select to_char(d,'YYYY-MM-DD'), c, s, 'e1', v, 30, false, $3, now()
		from generate_series($1::date, $2::date, interval '1 day') d
		cross join (values ('Apple Watch','hr',60::float8),('Apple Watch','hrv',40),('Apple Watch','sleep',7),('RingConn','sleep',9)) x(s, c, v)`, first, last, deviceNightsRuleVersion)
	rebuildLead(t, db, first, last)
	gridExec(t, db, `insert into health_records(received_at, automation_name, content_type, payload) values (now(), 't', 'application/json', '{}')`)
	stage := func(source, metric, at string, hours float64) {
		gridExec(t, db, `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
			select $1, $2, $3, 'hr', $4, 'live', 'ok', (select min(id) from health_records)`, metric, at, source, hours)
	}
	loc := time.UTC
	at := func(v string) time.Time {
		x, err := time.ParseInLocation("2006-01-02 15:04", v, loc)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	// 9 March: the watch slept 23:00-06:00 with half an hour awake, one stage sent twice, and napped 09:00-10:00.
	stage("Apple Watch", "sleep_core", "2026-03-08 23:00:01 +0000", 4)
	stage("Apple Watch", "sleep_deep", "2026-03-09 03:00:01 +0000", 3)
	stage("Apple Watch", "sleep_rem", "2026-03-09 04:00:01 +0000", 1)
	stage("Apple Watch", "sleep_awake", "2026-03-09 02:00:01 +0000", 0.5)
	stage("Apple Watch", "sleep_core", "2026-03-09 09:00:01 +0000", 1)
	ring := func(d string) health.CompletedSleepEpisode {
		return health.CompletedSleepEpisode{ID: "ring-" + d, Source: "RingConn", Start: at(d + " 00:00"), End: at(d + " 09:00")}
	}
	watch := health.CompletedSleepEpisode{ID: "watch", Source: "Apple Watch", Start: at("2026-03-07 00:00"), End: at("2026-03-07 07:00")}
	got, err := db.periodsOfLeadingDevice(ctx, "2026-03-07", "2026-03-09", loc, []health.CompletedSleepEpisode{watch, ring("2026-03-08"), ring("2026-03-09")})
	if err != nil {
		t.Fatal(err)
	}
	hours := map[string]float64{}
	for _, e := range got {
		hours[e.Source+" "+e.End.In(loc).Format(time.DateOnly)] += e.End.Sub(e.Start).Hours()
	}
	// The watch's own episodes stay as sent; 8 March has no stages of the watch, so the phone's episode stays.
	if len(hours) != 3 || hours["Apple Watch 2026-03-07"] != 7 || hours["RingConn 2026-03-08"] != 9 || math.Abs(hours["Apple Watch 2026-03-09"]-7.5) > 0.001 {
		t.Fatalf("hours by period: %+v", hours)
	}
}
