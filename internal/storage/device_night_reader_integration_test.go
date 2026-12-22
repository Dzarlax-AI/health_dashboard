package storage

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"testing"

	"health-receiver/internal/health"
)

// Two devices worn together: each value is judged by its own device's nights, a
// night without the lead is read from the other one, and what a device cannot
// measure costs nothing.
func TestReadinessNightsFollowTheLeadingDevice(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const first, last = "2026-01-01", "2026-03-10"
	const off = "2026-03-05" // the watch was charging
	const v = `insert into grid_device_nights (date, channel, source, epoch, value, n, provisional, rule_version, computed_at)
		select to_char(d,'YYYY-MM-DD'), $1, $2, 'e1', $3::float8 + (extract(doy from d)::int * 7) % 5, 30, false, $6, now()
		from generate_series($4::date, $5::date, interval '1 day') d`
	for _, s := range []struct {
		channel, source string
		value           float64
	}{{"hr", "Apple Watch", 60}, {"hrv", "Apple Watch", 40}, {"sleep", "Apple Watch", 6}, {"hr", "RingConn", 50}, {"sleep", "RingConn", 9}} {
		gridExec(t, db, v, s.channel, s.source, s.value, first, last, deviceNightsRuleVersion)
	}
	gridExec(t, db, `delete from grid_device_nights where source='Apple Watch' and date=$1`, off)
	// The watch sent only a total on one night; the ring's stages answer, the lead stays.
	const sent = "2026-03-08"
	gridExec(t, db, `update grid_device_nights set value=null, reason='no_night', sent_hours=15 where source='Apple Watch' and channel='sleep' and date=$1`, sent)
	rebuildLead(t, db, first, last)

	nights, ok, err := db.deviceNights(ctx, "2026-02-01", last)
	if err != nil || !ok {
		t.Fatalf("stored nights not read: %v %v", ok, err)
	}
	n := nights[off]
	if n == nil || n.HR == nil || n.HR.Source != "RingConn" || n.HRV != nil || n.Sleep == nil || n.Sleep.Source != "RingConn" {
		t.Fatalf("night without the lead: %+v", n)
	}
	if n = nights[last]; n.HR.Source != "Apple Watch" || n.HRV == nil || n.Sleep.Source != "Apple Watch" || len(n.Others) != 2 {
		t.Fatalf("night of both devices: %+v", n)
	}
	if n = nights[sent]; n.HR.Source != "Apple Watch" || n.Sleep.Source != "RingConn" {
		t.Fatalf("night with a sent total only: %+v", n)
	}

	series := &NightSeries{nights: nights}
	for date, source := range map[string]string{off: "RingConn", last: "Apple Watch"} {
		b := series.Baseline(date, health.NightChannelHR)
		lo := map[string]float64{"RingConn": 50, "Apple Watch": 60}[source]
		if b.Usability() != "" || b.N < 22 || b.Mean < lo || b.Mean > lo+4 {
			t.Fatalf("%s: norm %+v is not of %s", date, b, source)
		}
		in := nightInputFor(readinessScoreInput{Date: date}, nights)
		if in.SleepSource != source {
			t.Fatalf("%s: sleep of %q, want %s", date, in.SleepSource, source)
		}
		lo = map[string]float64{"RingConn": 9, "Apple Watch": 6}[source]
		for _, h := range in.Sleep {
			if h < lo || h > lo+4 {
				t.Fatalf("%s: hours %v of another device among %v", date, h, in.Sleep)
			}
		}
		for _, x := range in.NightHR {
			if x.Device != "" && x.Device != source {
				t.Fatalf("%s: heart rate of %s in the series of %s", date, x.Device, source)
			}
		}
	}

	// The scores of the nights around the missing one stay the ones of the watch alone.
	score := func() map[string]string {
		rows, err := db.readinessHistoryDecisions(ctx, "2026-02-20", last, true)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, r := range rows {
			if r.Raw == nil {
				t.Fatalf("%s has no score: %+v", r.Date, r)
			}
			out[r.Date] = fmt.Sprint(*r.Raw, r.ComponentsPresent)
		}
		return out
	}
	both := score()
	if len(both) != 19 {
		t.Fatalf("scored dates: %v", both)
	}
	gridExec(t, db, `delete from grid_device_nights where source='RingConn'`)
	rebuildLead(t, db, first, last)
	rows, err := db.readinessHistoryDecisions(ctx, "2026-02-20", last, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Raw != nil && r.Date < off && both[r.Date] != fmt.Sprint(*r.Raw, r.ComponentsPresent) {
			t.Fatalf("%s: the ring changed the watch's score: %s, alone %d", r.Date, both[r.Date], *r.Raw)
		}
	}

	// A newer night than the stored ones, or rows of another rule, mean the live nights.
	gridExec(t, db, `insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version)
		values ('2026-03-11',7,'Apple Watch','e1','h','complete','plausible','final','eligible',now(),'completed-night-sleep-v1')`)
	if _, ok, err := db.deviceNights(ctx, "2026-02-01", "2026-03-12"); err != nil || ok {
		t.Fatalf("nights that miss the newest one were served: %v %v", ok, err)
	}
	gridExec(t, db, `insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version)
		values ('2026-02-10',7,'Apple Watch','e1','h','complete','plausible','final','eligible',now(),'completed-night-sleep-v1')`)
	gridExec(t, db, `delete from grid_lead_device where date='2026-02-10'`)
	if _, ok, err := db.deviceNights(ctx, "2026-02-01", last); err != nil || ok {
		t.Fatalf("a range with a hole was served: %v %v", ok, err)
	}
	gridExec(t, db, `delete from completed_night_sleep where wake_date='2026-02-10'`)
	gridExec(t, db, `update grid_device_nights set rule_version=1 where date='2026-03-01'`)
	if _, ok, err := db.deviceNights(ctx, "2026-02-01", last); err != nil || ok {
		t.Fatalf("nights of another rule were served: %v %v", ok, err)
	}
}

// Refreshing one date after the other gives what one full pass gives, and the
// stored z of the grid is the z of the readers.
func TestDeviceNightsDayByDayEqualFullPass(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	seedV5Fixture(t, db, today, 45, 0)
	from := gridDay(today, 44)
	read := func() []string {
		t.Helper()
		rows, err := db.pool.Query(ctx, `select concat_ws('|',date,channel,source,value,n,hours_hit,window_hours,points_version,sent_hours,norm_mean,norm_sd,norm_reason) from grid_device_nights
			union all select concat_ws('|',date,role,source,reason) from grid_lead_device order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	// Without a full pass a single date has no history to stand on.
	if err := db.refreshRecentDeviceNights(ctx, today); err != nil || len(read()) != 0 {
		t.Fatalf("a profile without history got rows: %v", err)
	}
	if err := db.refreshDeviceNights(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	full := read()
	if len(full) == 0 {
		t.Fatal("no device nights")
	}
	gridExec(t, db, `delete from grid_device_nights where date >= $1`, gridDay(today, 6))
	gridExec(t, db, `delete from grid_lead_device where date >= $1`, gridDay(today, 6))
	for _, back := range []int{4, 2, 1, 0} { // two dates had no refresh of their own
		if err := db.refreshRecentDeviceNights(ctx, gridDay(today, back)); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(); !reflect.DeepEqual(got, full) {
		t.Fatalf("day by day %d rows differ from the full pass %d", len(got), len(full))
	}

	// A night that arrives late moves the norms after it too.
	gridExec(t, db, `delete from grid_device_nights where date = $1`, gridDay(today, 12))
	gridExec(t, db, `delete from grid_lead_device where date >= $1`, gridDay(today, 12))
	if err := db.rebuildDeviceNormsAndLead(ctx, gridDay(today, 12), today); err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(read(), full) {
		t.Fatal("the missing night changed nothing")
	}
	if err := db.refreshRecentDeviceNights(ctx, gridDay(today, 12)); err != nil {
		t.Fatal(err)
	}
	if got := read(); !reflect.DeepEqual(got, full) {
		t.Fatal("a late night left stale norms behind")
	}
	if err := db.rebuildGridRange(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	series, err := db.NightSeriesContext(ctx, from, today)
	if err != nil {
		t.Fatal(err)
	}
	var checked int
	for back := 0; back < 10; back++ {
		d := gridDay(today, back)
		var z *float64
		if err := db.pool.QueryRow(ctx, `select night_rhr_z from grid_daily_composites where date=$1`, d).Scan(&z); err != nil {
			t.Fatal(err)
		}
		if want := series.Baseline(d, health.NightChannelHR).ZToday(health.NightEstimatorMeanSD); z != nil && want != nil {
			checked++
			if math.Abs(*z-*want) > 1e-5 {
				t.Fatalf("%s: grid z %v, readers %v", d, *z, *want)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no z to compare")
	}
}
