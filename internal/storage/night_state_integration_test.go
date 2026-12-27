package storage

import (
	"testing"
	"time"
)

// One stored night: how long it was, when it began and ended, and from when it counts.
func TestNightState(t *testing.T) {
	type stage struct {
		metric string
		shift  int // days from the wake date
		at     string
		hours  float64
	}
	core := func(shift int, at string, hours float64) stage { return stage{"sleep_core", shift, at, hours} }
	for _, tc := range []struct {
		name     string
		zone     string
		stages   []stage
		steps    []string // local times of the wake date
		sent     float64  // a day total without stages
		usual    float64  // the nights of the 12 dates before
		night    float64
		nap      float64
		sleep    string // local times
		wake     string
		over     string
		reason   string
		noRow    bool
		dayTotal float64
	}{
		{name: "steps after the sleep", stages: []stage{core(0, "00:00:01", 6)}, steps: []string{"06:10"}, night: 6, sleep: "00:00", wake: "06:00", over: "06:30", reason: "steps"},
		{name: "a walk at night is not waking", stages: []stage{core(0, "00:00:01", 3), core(0, "03:20:01", 3)}, steps: []string{"03:05"}, night: 6, sleep: "00:00", wake: "06:20", over: "12:00", reason: "noon"},
		{name: "steps before waking within the same hour", stages: []stage{core(0, "00:00:01", 6.75)}, steps: []string{"06:05"}, night: 6.75, sleep: "00:00", wake: "06:45", over: "12:00", reason: "noon"},
		{name: "steps long after the sleep", stages: []stage{core(0, "00:00:01", 6)}, steps: []string{"09:15"}, night: 6, sleep: "00:00", wake: "06:00", over: "09:15", reason: "steps"},
		{name: "a night of the usual length counts at once", stages: []stage{core(-1, "23:00:01", 8)}, usual: 7, night: 8, sleep: "23:00", wake: "07:00", over: "07:00", reason: "usual"},
		{name: "a shorter one waits for steps", stages: []stage{core(-1, "23:00:01", 5)}, usual: 7, steps: []string{"04:10"}, night: 5, sleep: "23:00", wake: "04:00", over: "04:30", reason: "steps"},
		{name: "a sleep up to noon", stages: []stage{core(0, "05:00:01", 6.75)}, night: 6.75, sleep: "05:00", wake: "11:45", over: "12:15", reason: "noon"},
		{name: "a pause of two hours is one night", stages: []stage{core(-1, "22:00:01", 3), core(0, "03:00:01", 4)}, steps: []string{"01:30", "07:05"}, night: 7, sleep: "22:00", wake: "07:00", over: "07:30", reason: "steps"},
		{name: "a night and a nap", stages: []stage{core(0, "00:00:01", 6), core(0, "15:00:01", 1)}, steps: []string{"06:10"}, night: 6, nap: 1, sleep: "00:00", wake: "06:00", over: "06:30", reason: "steps"},
		{name: "a nap alone is no night", stages: []stage{core(0, "15:00:01", 1)}, noRow: true},
		{name: "only a day total was sent", sent: 6.5, dayTotal: 6.5, over: "12:00", reason: "noon"},
		{name: "far east of UTC", zone: "Australia/Brisbane", stages: []stage{core(0, "00:00:01", 6)}, steps: []string{"06:10"}, night: 6, sleep: "00:00", wake: "06:00", over: "06:30", reason: "steps"},
		{name: "far west of UTC", zone: "America/Los_Angeles", stages: []stage{core(-1, "23:00:01", 7)}, steps: []string{"06:10"}, night: 7, sleep: "23:00", wake: "06:00", over: "06:30", reason: "steps"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, cleanup := testDB(t)
			defer cleanup()
			ctx := t.Context()
			if tc.zone == "" {
				tc.zone = "UTC"
			}
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			gridExec(t, db, `insert into settings(key,value) values('timezone',$1) on conflict (key) do update set value=excluded.value`, tc.zone)
			record := insertTestRawRecord(t, db, "night-state")
			date := time.Now().In(loc).AddDate(0, 0, -3).Format(isoDate)
			local := func(shift int, at string) time.Time {
				v, err := time.ParseInLocation(isoDate+" 15:04:05", addDaysText(date, shift)+" "+at, loc)
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			point := func(metric string, at time.Time, qty float64, units string) {
				gridExec(t, db, `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id) values($1,$2,'Apple Watch',$3,$4,'live','ok',$5)`,
					metric, at.Format("2006-01-02 15:04:05 -0700"), units, qty, record)
			}
			if tc.usual > 0 {
				for i := 1; i <= 12; i++ {
					point("sleep_core", local(-i, "00:00:01"), tc.usual, "hr")
					point("sleep_total", local(-i, "00:00:00"), tc.usual, "hr")
				}
			}
			for _, s := range tc.stages {
				point(s.metric, local(s.shift, s.at), s.hours, "hr")
			}
			total := tc.sent
			if total == 0 {
				total = 1 // the day total the phone always sends beside the stages
			}
			point("sleep_total", local(0, "00:00:00"), total, "hr")
			for _, at := range tc.steps {
				point("step_count", local(0, at+":00"), 20, "count")
			}
			if err := db.refreshDeviceNights(ctx, addDaysText(date, -13), addDaysText(date, 1)); err != nil {
				t.Fatal(err)
			}
			days, err := db.sleepDays(ctx, date, date)
			if err != nil {
				t.Fatal(err)
			}
			d, ok := days[date]
			if tc.noRow {
				if ok && d.Night > 0 {
					t.Fatalf("a nap became a night: %+v", d)
				}
				return
			}
			clock := func(v *time.Time) string {
				if v == nil {
					return ""
				}
				return v.In(loc).Format("15:04")
			}
			if !ok || d.Night != tc.night || d.Nap != tc.nap || clock(d.SleepAt) != tc.sleep || clock(d.WakeAt) != tc.wake {
				t.Fatalf("night = %+v (%s-%s), want %g + %g, %s-%s", d, clock(d.SleepAt), clock(d.WakeAt), tc.night, tc.nap, tc.sleep, tc.wake)
			}
			if tc.dayTotal > 0 && d.Total != tc.dayTotal {
				t.Fatalf("total = %g, want %g", d.Total, tc.dayTotal)
			}
			var reason string
			if err := db.pool.QueryRow(ctx, `select over_reason from grid_sleep_days where date=$1`, date).Scan(&reason); err != nil {
				t.Fatal(err)
			}
			if clock(&d.OverAt) != tc.over || reason != tc.reason || d.OverAt.In(loc).Format(isoDate) != date {
				t.Fatalf("over at %s (%s), want %s (%s)", d.OverAt.In(loc), reason, tc.over, tc.reason)
			}
		})
	}
}

// The night joins the balance as soon as it is over; the period the phone closes at noon
// takes its place and is not added to it.
func TestFinishedNightJoinsTheBalance(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	const day = "2026-06-20"
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	record := insertTestRawRecord(t, db, "balance-night")
	for back := range 20 {
		start := time.Date(2026, 6, 20-back, 0, 30, 0, 0, time.UTC)
		gridExec(t, db, `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id) values('sleep_core',$1,'Watch','hr',6,'live','ok',$2)`,
			start.Format("2006-01-02 15:04:05 -0700"), record)
	}
	if err := db.refreshDeviceNights(ctx, "2026-06-01", day); err != nil {
		t.Fatal(err)
	}
	last := func() (float64, int) {
		t.Helper()
		b, err := db.SleepDurationBalanceForDisplay(ctx, day, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if len(b.Periods) == 0 || b.Periods[len(b.Periods)-1].WakeDate != day {
			return 0, b.MeasuredPeriods
		}
		return b.Periods[len(b.Periods)-1].TotalSleepHours, b.MeasuredPeriods
	}
	if hours, n := last(); hours != 6 || n != 14 {
		t.Fatalf("a finished night: %v h, %d periods", hours, n)
	}
	gridExec(t, db, `update grid_sleep_days set over_at=now()+interval '1 minute' where date=$1`, day)
	if hours, n := last(); hours != 0 || n != 13 {
		t.Fatalf("a night that may go on: %v h, %d periods", hours, n)
	}
	noon := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	gridExec(t, db, `insert into sleep_period_coverage(wake_date,source_epoch,capture_completeness,coverage_generation,covered_interval_start,covered_interval_end,observed_at,input_hash)
		values ($1,'e','complete','g',$2,$3,$3,'h')`, day, noon.AddDate(0, 0, -1), noon)
	gridExec(t, db, `update grid_sleep_days set over_at=now() where date=$1`, day)
	if hours, n := last(); hours != 6 || n != 14 {
		t.Fatalf("the period closed by the phone: %v h, %d periods", hours, n)
	}
}
