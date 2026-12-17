package storage

import (
	"testing"
	"time"
)

// The typical wake time of the morning cap is the published insight_day/2 or /3
// value; with none published it is the Go median as before. Parity of the cap
// itself: the same MorningCapTime rules, fed with the published minutes.
func TestMorningCapUsesPublishedTypicalWake(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := unit.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(hdbtDDL)
	exec(decisionJournalDDL)
	exec(`update hdbt_state set shadow_enabled=true`)

	loc, _ := time.LoadLocation("Europe/Belgrade")
	now := time.Date(2026, 12, 7, 6, 15, 0, 0, loc) // a Monday
	today, yesterday, older := "2026-12-07", "2026-12-06", "2026-12-05"
	seq := 0
	publish := func(key string, version int, typical string, ageMinutes int) {
		t.Helper()
		seq++
		hash := key + "-" + typical + "-" + string(rune('a'+seq))
		exec(`insert into hdbt_decision_inputs(metric,decision_key,input_hash,captured_at,formula_version,inputs,result)
 values ('insight_day',$1,$2,now() - $3 * interval '1 minute',$4,'{}'::jsonb,'{}'::jsonb)`, key, hash, ageMinutes, version)
		exec(`insert into hdbt_decision_results(metric,decision_key,input_hash,formula_version,result)
 values ('insight_day',$1,$2,$3,jsonb_build_object('schema','insight_day/'||$3::text,'typical_wake_min',$4::jsonb))`, key, hash, version, typical)
	}
	reads := func(on bool) {
		exec(`update hdbt_state set shadow_enabled=$1`, on)
	}
	clear := func() {
		exec(`delete from hdbt_decision_results; delete from hdbt_decision_queue; delete from hdbt_decision_inputs`)
	}
	expect := func(name string, want int, wantOK bool) {
		t.Helper()
		got, ok := unit.PublishedTypicalWake(ctx, now, loc)
		if ok != wantOK || (ok && got != want) {
			t.Fatalf("%s: got %d ok=%v, want %d ok=%v", name, got, ok, want, wantOK)
		}
	}
	defaults := NotifyConfig{Timezone: "Europe/Belgrade", MorningWeekdayHour: 7, MorningWeekendHour: 9}
	capOf := func() time.Time { return unit.MorningCapAtContext(ctx, defaults, now) }
	// Report hours are derived, not configured: without a typical wake the
	// fallback morning hour 8 + 4 gives 12:00.
	staticCap := time.Date(2026, 12, 7, 12, 0, 0, 0, loc)

	// No result is published: unknown, the configured fallback applies.
	reads(true)
	expect("empty journal", 0, false)
	if got := capOf(); !got.Equal(staticCap) {
		t.Fatalf("no result and no wake rows: cap %v, want static %v", got, staticCap)
	}

	// A result exists but the worker is not enrolled (published reads are off).
	publish(today, 2, "450", 5)
	reads(false)
	expect("not enrolled", 0, false)
	if got := capOf(); !got.Equal(staticCap) {
		t.Fatalf("not enrolled: cap %v", got)
	}
	// With canonical wake rows the Go median (07:00) stands in for the missing
	// result, exactly as before; the published value wins once readable.
	for i := 1; i <= 8; i++ {
		metric := validWakeMetric()
		wake := time.Now().In(loc).AddDate(0, 0, -i)
		wake = time.Date(wake.Year(), wake.Month(), wake.Day(), 7, 0, 0, 0, loc)
		metric.MetricDate = wake.Format(time.DateOnly)
		metric.ValueTimestamp = &wake
		if err := unit.SaveDerivedMetric(metric); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := capOf(), time.Date(2026, 12, 7, 8, 0, 0, 0, loc); !got.Equal(want) {
		t.Fatalf("reads off with wake rows: cap %v, want Go median %v", got, want)
	}
	reads(true)

	// Today's published result: 07:30 + 1 h.
	expect("today published", 450, true)
	if got, want := capOf(), time.Date(2026, 12, 7, 8, 30, 0, 0, loc); !got.Equal(want) {
		t.Fatalf("cap %v, want %v", got, want)
	}
	// It equals the pure rule fed with the same wake time.
	if got, want := capOf(), MorningCapTime(MorningCapInputs{Loc: loc, WeekdayHour: 7, WeekendHour: 9, TypicalWakeOK: true, TypicalHour: 7, TypicalMinute: 30}, now); !got.Equal(want) {
		t.Fatalf("cap %v differs from the rule %v", got, want)
	}

	// Two receipts the same day: the later capture wins.
	publish(today, 2, "480", 1)
	expect("later receipt wins", 480, true)

	// A /3 result carries the same field: the newest capture of /2 or /3 wins.
	publish(today, 3, "465", 0)
	expect("/3 result is read", 465, true)
	publish(today, 4, "470", -1)
	expect("/4 result is read", 470, true)
	publish(today, 5, "475", -2)
	expect("/5 result is read", 475, true)
	// a /5 result of yesterday stands in when today has none
	clear()
	publish(yesterday, 5, "430", 60)
	expect("/5 result of yesterday stands in", 430, true)

	// Today wins over yesterday; yesterday stands in when today has none.
	clear()
	publish(yesterday, 2, "420", 60)
	expect("yesterday stands in", 420, true)
	publish(today, 2, "455", 5)
	expect("today wins", 455, true)

	// Older days, /1 results, null/missing/out-of-range values and blocked results are not used.
	clear()
	publish(older, 2, "450", 5)
	expect("two days old", 0, false)
	publish(today, 1, "450", 5)
	expect("/1 result", 0, false)
	clear()
	publish(today, 2, "null", 5)
	expect("null typical wake", 0, false)
	clear()
	publish(today, 2, "1500", 5)
	expect("out of range", 0, false)
	clear()
	publish(today, 2, "450.5", 5)
	expect("fractional", 0, false)
	clear()
	publish(today, 2, "0", 5)
	expect("midnight is a value", 0, true)
	clear()
	publish(today, 2, "450", 5)
	exec(`update hdbt_decision_queue set blocked_reason='x'`)
	expect("blocked", 0, false)

	// Late wake: the cap is clamped to 23:00 by the rule.
	clear()
	publish(today, 2, "1410", 5)
	if got, want := capOf(), time.Date(2026, 12, 7, 23, 0, 0, 0, loc); !got.Equal(want) {
		t.Fatalf("clamped cap %v, want %v", got, want)
	}
}
