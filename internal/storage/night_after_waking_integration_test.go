package storage

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

// partialNight stores 28 ordinary days of 7.5 h, two short nights before today and
// today's night, which is over at over. The phone marks today's night as partial.
func partialNight(t *testing.T, db *DB, today string, hours float64, over time.Time) {
	t.Helper()
	gridExec(t, db, `truncate grid_daily_readiness, grid_daily_nights, completed_night_sleep, grid_sleep_days`)
	for back := 30; back >= 0; back-- {
		date, sleep, capture := subtractDays(today, back), 7.5, "complete"
		switch {
		case back == 0:
			sleep, capture = hours, "partial"
		case back <= 3:
			sleep = 6.5
		}
		gridExec(t, db, `insert into grid_daily_readiness (date,display_score,status,confidence,cap_reason,receipt,formula_version,rule_version,provisional,computed_at)
			values ($1,70,'ok','high','','{}',8,1,false,now())`, date)
		gridExec(t, db, `insert into grid_daily_nights (date,night,hr_baseline,hrv_baseline,resp_points,spo2_points,wrist_points,sleep_hours,rule_version,provisional,computed_at) values ($1,'{}','{}','{}','{}','{}','{}',$2,1,false,now())`, date, sleep)
		gridExec(t, db, `insert into completed_night_sleep (wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,duration_assessment,
			finalization_state,claim_eligibility,observed_at,algorithm_version) values ($1,$2,'Watch','e','h',$3,'plausible','provisional','ineligible',now(),'v')`, date, sleep, capture)
		gridExec(t, db, `insert into grid_sleep_days (date,source,method,night_hours,nap_hours,total_hours,provisional,over_at,rule_version,computed_at)
			values ($1::text,'Watch','stages',$2,0,$2,false,case when $3::int > 0 then ($1::text::date + interval '9 hours') at time zone 'UTC' else $4::timestamptz end,$5,now())`,
			date, sleep, back, over, sleepDaysRuleVersion)
	}
}

// The phone confirms a night after noon. The conclusion does not wait for that: the
// night counts from over_at of grid_sleep_days on (night_state_v1, TestNightState).
func TestNightCountsAfterWaking(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const today = "2026-06-30"
	now := time.Date(2026, 6, 30, 10, 16, 0, 0, time.UTC)
	for _, c := range []struct {
		name    string
		hours   float64
		over    bool
		partial bool
		reason  string // sleep reason of the hour, "" for none
	}{
		{"a long night", 9, true, false, "night_long"},
		{"a usual night ends no debt of the nights before", 7.5, true, false, "sleep_debt"},
		{"a short night may still go on", 5, false, true, "sleep_debt"},
		{"a short night is over", 5, true, false, "night_short"},
		{"a night that lifts the debt only when it is over", 7.4, false, true, "sleep_debt"},
	} {
		over := now.Add(time.Minute)
		if c.over {
			over = now
		}
		partialNight(t, db, today, c.hours, over)
		var partial bool
		var reasons []string
		if err := db.pool.QueryRow(t.Context(), `select night_partial, reasons from (`+db.gridConclusionSQL(today, today, now)+`) c where local_hour=10`).
			Scan(&partial, &reasons); err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, r := range []string{"night_short", "sleep_debt", "night_long"} {
			if slices.Contains(reasons, r) {
				got = r
			}
		}
		if partial != c.partial || got != c.reason {
			t.Errorf("%s: partial %v, %q; want %v, %q", c.name, partial, got, c.partial, c.reason)
		}
	}

	// A past day is over whatever the phone confirmed.
	gridExec(t, db, `update completed_night_sleep set capture_completeness='partial'`)
	var past int
	if err := db.pool.QueryRow(t.Context(), `select count(*) from (`+db.gridConclusionSQL("2026-06-25", "2026-06-29", now)+`) c where night_partial`).Scan(&past); err != nil || past != 0 {
		t.Fatalf("partial hours of past days: %d, %v", past, err)
	}
}

// Without an upload only the clock tells that the night is over.
func TestAdvanceCountsTheNightAfterWaking(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	// A zone where it is 14:xx now, so the test does not depend on the hour it runs at.
	offset := 14 - time.Now().UTC().Hour()
	if offset < -12 {
		offset += 24
	}
	zone := fmt.Sprintf("Etc/GMT%+d", -offset)
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSettings(map[string]string{"timezone": zone}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(loc)
	today := now.Format(isoDate)
	partialNight(t, db, today, 5, now.Add(10*time.Minute))
	conclusionHour(t, db, today, now.Hour(), "usual", []string{}, 70.0, nil, true)
	partial := func() (p bool) {
		t.Helper()
		if err := db.pool.QueryRow(ctx, `select night_partial from grid_hourly_conclusions where date=$1 and local_hour=$2`, today, now.Hour()).Scan(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := db.AdvanceDayConclusion(ctx, now); err != nil || !partial() {
		t.Fatalf("before the end of the night: partial %v, %v", partial(), err)
	}
	gridExec(t, db, `update grid_sleep_days set over_at=$2 where date=$1`, today, now.Add(-time.Minute))
	if err := db.AdvanceDayConclusion(ctx, now); err != nil || partial() {
		t.Fatalf("after the end of the night: partial %v, %v", partial(), err)
	}
	if c, err := db.PublishedDayConclusion(ctx, today); err != nil || c == nil || !slices.Contains(c.Reasons, "night_short") {
		t.Fatalf("published %+v, %v", c, err)
	}
}
