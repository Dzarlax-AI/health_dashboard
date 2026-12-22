package storage

import (
	"context"
	"math"
	"testing"
)

type deviceNight struct {
	window, reason *string
	value          *float64
}

func readDeviceNight(t *testing.T, db *DB, date, channel, source string) *deviceNight {
	t.Helper()
	rows, err := db.pool.Query(t.Context(), `select window_source, reason, value from grid_device_nights
		where date=$1 and channel=$2 and source=$3`, date, channel, source)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	var n deviceNight
	if err := rows.Scan(&n.window, &n.reason, &n.value); err != nil {
		t.Fatal(err)
	}
	return &n
}

// Two devices worn together each keep their own night; the owner's values are
// the ones the grid already serves.
func TestDeviceNightsKeepEveryDevice(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	seedV5Fixture(t, db, today, 12, 0)
	from := gridDay(today, 11)
	const days = `with days as (select d::date as day from generate_series($1::date, $2::date, interval '1 day') d) `
	const point = `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id) select p.*, (select min(id) from health_records) from (`
	const at = `to_char(ts,'YYYY-MM-DD HH24:MI:SS')||' +0000'`
	for _, q := range []string{
		// The ring sleeps 22:00-06:00, 8 hours, and sends one stage twice under shifted starts.
		days + `insert into night_sleep_coverage_commitments(wake_date,source,metric_date,source_epoch,capture_completeness,
			coverage_generation,covered_interval_start,covered_interval_end,observed_at,input_hash)
			select day::text,'RingConn',day::text||' 00:00:00 +0000','e1','complete','g',
			((day-1)::text||' 12:00:00+00')::timestamptz,(day::text||' 12:00:00+00')::timestamptz,now(),'h' from days`,
		days + point + `select 'sleep_core', (day-1)::text||' 22:00:01 +0000','RingConn','hr',4,'live','ok' from days
			union all select 'sleep_deep', day::text||' 02:00:01 +0000','RingConn','hr',4,'live','ok' from days
			union all select 'sleep_deep', day::text||' 02:30:01 +0000','RingConn','hr',3,'live','ok' from days
			union all select 'sleep_total', day::text||' 00:00:00 +0000','RingConn','hr',15,'live','ok' from days) p`,
		// The ring reads 8 bpm lower, the strap has no sleep of its own.
		days + point + `select 'heart_rate', ` + at + `, 'RingConn','count/min',45,'live','ok'
			from days cross join lateral generate_series((day-1)+time '22:05', day+time '05:55', interval '5 minutes') ts) p`,
		days + point + `select 'heart_rate', ` + at + `, 'Strap','count/min',61,'live','ok'
			from days cross join lateral generate_series((day-1)+time '23:05', day+time '05:55', interval '5 minutes') ts) p`,
		days + point + `select 'blood_oxygen_saturation', day::text||' 03:00:00 +0000', s.source,'%',s.v,'live','ok'
			from days cross join (values ('Apple Watch',95),('RingConn',98)) s(source,v)) p`,
		days + `insert into hourly_metrics(metric_name,hour,source,avg_val,min_val,max_val,sample_count)
			select m.metric, day::text||' 03', m.source, m.v, m.v, m.v, 1 from days cross join (values
			('resting_heart_rate','Apple Watch',63),('resting_heart_rate','RingConn',48),
			('heart_rate','Strap',61)) m(metric,source,v) on conflict do nothing`,
	} {
		gridExec(t, db, q, from, today)
	}
	// One ring night is two hours long, with an oxygen reading inside it.
	short := gridDay(today, 5)
	gridExec(t, db, `delete from metric_points where source='RingConn' and metric_name='sleep_deep' and substring(date,1,10)=$1`, short)
	gridExec(t, db, `update metric_points set qty=2 where source='RingConn' and metric_name='sleep_core' and substring(date,1,10)=$1`, gridDay(today, 6))
	gridExec(t, db, point+`select 'blood_oxygen_saturation',$1||' 23:00:00 +0000','RingConn','%',98,'live','ok') p`, gridDay(today, 6))
	// One watch night tells only sleep from waking, 6 hours of a longer episode; another has no stages.
	coarse, bare := gridDay(today, 8), gridDay(today, 9)
	for _, d := range []string{coarse, bare} {
		gridExec(t, db, `delete from metric_points where source='Apple Watch' and metric_name in ('sleep_deep','sleep_rem','sleep_core','sleep_awake')
			and date between (($1::date-1)::text||' 12') and ($1||' 12')`, d)
	}
	gridExec(t, db, point+`select 'sleep_unspecified', $1||' 00:00:01 +0000','Apple Watch','hr',6,'live','ok') p`, coarse)
	// One ring sleep runs past noon, where the stored night ends; the afternoon nap is not part of it.
	late := gridDay(today, 4)
	gridExec(t, db, `delete from metric_points where source='RingConn' and metric_name like 'sleep_%' and metric_name <> 'sleep_total'
		and date between (($1::date-1)::text||' 12') and ($1||' 12')`, late)
	gridExec(t, db, point+`select m, $1||' '||at||' +0000','RingConn','hr',h,'live','ok' from (values
		('sleep_core','04:00:01',4.0),('sleep_core','08:00:01',4.5),('sleep_rem','12:45:00',1.0),('sleep_awake','13:45:00',1.25),('sleep_core','15:00:00',1.0)) v(m,at,h)) p`, late)
	if err := db.refreshDeviceNights(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	if err := db.rebuildGridRange(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	if n := readDeviceNight(t, db, short, "sleep", "RingConn"); n == nil || n.reason == nil || *n.reason != "sleep_outlier" {
		t.Fatalf("short ring night: %+v", n)
	}
	for _, channel := range []string{"hr", "spo2"} {
		if n := readDeviceNight(t, db, short, channel, "RingConn"); n != nil {
			t.Fatalf("%s of an implausible night is stored: %+v", channel, n)
		}
	}

	if n := readDeviceNight(t, db, late, "sleep", "RingConn"); n == nil || n.value == nil || math.Abs(*n.value-9.5) > 0.001 {
		t.Fatalf("ring night past noon: %+v %v", n, *n.value)
	}
	if n := readDeviceNight(t, db, coarse, "sleep", "Apple Watch"); n == nil || n.value == nil || math.Abs(*n.value-6) > 0.001 || n.reason != nil {
		t.Fatalf("coarse watch night: %+v", n)
	}
	if n := readDeviceNight(t, db, bare, "sleep", "Apple Watch"); n == nil || n.value != nil || n.reason == nil || *n.reason != "no_stages" {
		t.Fatalf("watch night without stages: %+v", n)
	}

	var nights, sameHR, sameHRV, sameOxygen int
	if err := db.pool.QueryRow(ctx, `select count(*), count(*) filter (where hr.value = (g.night#>>'{HR,Value}')::float8),
		count(*) filter (where hrv.value = (g.night#>>'{HRV,Value}')::float8),
		count(*) filter (where ox.value = (select avg(v) from unnest(g.spo2_points) v))
		from grid_daily_nights g
		left join grid_device_nights hr on hr.date=g.date and hr.channel='hr' and hr.source=g.night#>>'{HR,Source}'
		left join grid_device_nights hrv on hrv.date=g.date and hrv.channel='hrv' and hrv.source=g.night#>>'{HRV,Source}'
		left join grid_device_nights ox on ox.date=g.date and ox.channel='spo2' and ox.source='Apple Watch'`).
		Scan(&nights, &sameHR, &sameHRV, &sameOxygen); err != nil {
		t.Fatal(err)
	}
	if nights != 12 || sameHR != nights || sameHRV != nights || sameOxygen != nights {
		t.Fatalf("owner nights %d, same hr %d, hrv %d, spo2 %d", nights, sameHR, sameHRV, sameOxygen)
	}

	d := gridDay(today, 3)
	for _, tc := range []struct {
		channel, source, window string
		want                    float64
	}{
		{"hr", "RingConn", "RingConn", 45},
		{"spo2", "RingConn", "Apple Watch", 98},
		{"sleep", "RingConn", "RingConn", 8}, // each moment once, not the 15 hours the phone added up
		{"hr", "Strap", "Apple Watch", 61},
		{"rhr", "Apple Watch", "", 63},
		{"rhr", "RingConn", "", 48},
	} {
		n := readDeviceNight(t, db, d, tc.channel, tc.source)
		if n == nil || n.value == nil || math.Abs(*n.value-tc.want) > 0.001 || n.reason != nil {
			t.Fatalf("%s of %s: %+v, want %v", tc.channel, tc.source, n, tc.want)
		}
		if tc.channel == "spo2" {
			continue
		}
		if (n.window == nil) != (tc.window == "") || n.window != nil && *n.window != tc.window {
			t.Fatalf("%s of %s read window %v, want %q", tc.channel, tc.source, n.window, tc.window)
		}
	}
	// What a device cannot measure is not a gap.
	if n := readDeviceNight(t, db, d, "hrv", "RingConn"); n != nil {
		t.Fatalf("the ring has an hrv row: %+v", n)
	}
	if n := readDeviceNight(t, db, d, "sleep", "Strap"); n != nil {
		t.Fatalf("the strap has a sleep row: %+v", n)
	}

	// A second pass replaces the rows of its dates.
	gridExec(t, db, `delete from metric_points where source='RingConn' and substring(date,1,10) >= $1`, gridDay(today, 2))
	gridExec(t, db, `delete from night_sleep_coverage_commitments where wake_date >= $1`, gridDay(today, 1))
	if err := db.refreshDeviceNights(ctx, gridDay(today, 1), today); err != nil {
		t.Fatal(err)
	}
	if n := readDeviceNight(t, db, today, "hr", "RingConn"); n != nil {
		t.Fatalf("a removed night kept its row: %+v", n)
	}
	if n := readDeviceNight(t, db, d, "hr", "RingConn"); n == nil {
		t.Fatal("a date outside the pass lost its row")
	}
}
