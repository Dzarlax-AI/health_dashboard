package storage

import (
	"math"
	"slices"
	"testing"
	"time"

	"health-receiver/internal/health"
)

// Every reader of sleep duration names the hours of grid_sleep_days: the night and a
// nap where the phone's total differs from the device's stages, a date with only a
// sent total, and a date with no sleep at all.
func TestSleepReadersNameOneDuration(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := t.Context()
	seedV5Fixture(t, db, today, 12, 0)
	gridExec(t, db, `insert into settings(key,value) values('timezone','UTC') on conflict (key) do update set value=excluded.value`)
	from, napped, sent, none := gridDay(today, 11), gridDay(today, 4), gridDay(today, 6), gridDay(today, 8)
	for _, d := range []string{napped, sent, none} {
		gridExec(t, db, `delete from metric_points where metric_name like '%sleep%' and date between (($1::date-1)::text||' 12') and ($1||' 23:59:59 +0000')`, d)
		gridExec(t, db, `delete from hourly_metrics where metric_name like 'sleep_%' and substring(hour,1,10)=$1`, d)
		gridExec(t, db, `delete from daily_scores where date=$1`, d)
	}
	points := func(d, rows string) {
		t.Helper()
		gridExec(t, db, `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
			select m, ($1::date+shift)::text||' '||at||' +0000', 'Apple Watch', 'hr', h, 'live', 'ok', (select min(id) from health_records) from (values `+rows+`) v(m,shift,at,h)`, d)
	}
	// 6.5 h of night by the stages and 1.5 h of nap; the phone sent 3 h.
	points(napped, `('sleep_core',-1,'23:00:01',6.5),('sleep_unspecified',0,'15:00:00',1.5),('sleep_total',0,'00:00:00',3.0)`)
	points(sent, `('sleep_total',0,'00:00:00',5.0)`)
	gridExec(t, db, `insert into daily_scores(date,sleep_total) values($1,3),($2,5)`, napped, sent)
	if err := db.refreshDeviceNights(ctx, from, today); err != nil {
		t.Fatal(err)
	}

	near := func(got, want float64) bool { return math.Abs(got-want) < 0.001 }
	summary, err := db.GetSleepSummary(from, today)
	if err != nil {
		t.Fatal(err)
	}
	nights := map[string]SleepNight{}
	for _, n := range summary {
		nights[n.Date] = n
	}
	rows, err := db.LoadSleepRows(from, today)
	if err != nil {
		t.Fatal(err)
	}
	recovery := map[string]float64{}
	for _, r := range rows {
		if r.Total != nil {
			recovery[r.Date] = *r.Total
		}
	}
	energy, err := db.loadDailyEnergyInputs(ctx, from, today)
	if err != nil {
		t.Fatal(err)
	}
	for date, total := range map[string]float64{napped: 8, sent: 5} {
		series, err := db.MetricDataForContractContext(ctx, "sleep_total", date, date+" 23:59:59", "day", "SUM", false)
		if err != nil || len(series) != 1 || !near(series[0].Qty, total) {
			t.Fatalf("%s series: %+v %v", date, series, err)
		}
		low, err := db.DetectLowSleepContextPrompt(date)
		if err != nil {
			t.Fatal(err)
		}
		in := energy[date].SleepTotal
		if !near(nights[date].Total, total) || !near(recovery[date], total) || !near(low.SleepHours, total) || in == nil || !near(*in, total) {
			t.Fatalf("%s: summary %+v recovery %v low sleep %v energy %v, want %v", date, nights[date], recovery[date], low.SleepHours, in, total)
		}
	}
	if !near(nights[napped].Night, 6.5) || !near(nights[napped].Nap, 1.5) || nights[sent].Night != 0 {
		t.Fatalf("night and nap: %+v %+v", nights[napped], nights[sent])
	}
	if _, ok := nights[none]; ok || recovery[none] != 0 || energy[none].SleepTotal != nil {
		t.Fatalf("a date without sleep: %+v %v", nights[none], recovery[none])
	}
	if low, err := db.DetectLowSleepContextPrompt(none); err != nil || low.SleepHours != 0 {
		t.Fatalf("a date without sleep: %+v %v", low, err)
	}

	// The conclusion judges the night, never the day with its naps.
	for _, date := range []string{napped, sent, none} {
		gridExec(t, db, `delete from grid_daily_readiness where date=$1`, date)
		gridExec(t, db, `insert into grid_daily_readiness(date,status,confidence,cap_reason,receipt,formula_version,rule_version,provisional,computed_at)
			values($1,'fair','high','','{}',1,1,false,now())`, date)
		var night *float64
		if err := db.pool.QueryRow(ctx, `select sleep from (`+db.gridConclusionSQL(date, date, time.Now().UTC(), true)+`) c where local_hour=12`).Scan(&night); err != nil {
			t.Fatal(err)
		}
		if date == napped && (night == nil || !near(*night, 6.5)) || date != napped && night != nil {
			t.Fatalf("conclusion night of %s: %v", date, night)
		}
	}
}

// The night series of the sleep card keeps a sent night total only where the date
// has no sleep day.
func TestNightsOfSleepDays(t *testing.T) {
	got := nightsOfSleepDays(
		[]health.DatedSample{{Date: "2026-01-03", Val: 9}, {Date: "2026-01-02", Val: 9}, {Date: "2026-01-01", Val: 9}},
		map[string]sleepDay{"2026-01-03": {Night: 6}, "2026-01-02": {Total: 5}})
	want := []health.DatedSample{{Date: "2026-01-03", Val: 6}, {Date: "2026-01-01", Val: 9}}
	if !slices.Equal(got, want) {
		t.Fatalf("nights = %+v, want %+v", got, want)
	}
	if got = nightsOfSleepDays(nil, map[string]sleepDay{"2026-01-03": {Night: 6}}); !slices.Equal(got, want[:1]) {
		t.Fatalf("nights without sent totals = %+v", got)
	}
}
