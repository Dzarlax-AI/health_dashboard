package storage

import (
	"math"
	"testing"
	"time"
)

// storedWakeTimes stores the sleeps of one watch around day, computes the nights and
// reads the waking of day and the onset after it. day carries the zone of the profile.
func storedWakeTimes(t *testing.T, db *DB, sleeps []sleepSegment, day time.Time) (wake, onset float64, imputed bool) {
	t.Helper()
	gridExec(t, db, `truncate metric_points`)
	gridExec(t, db, `insert into settings(key,value) values('timezone',$1) on conflict (key) do update set value=excluded.value`, day.Location().String())
	record := insertTestRawRecord(t, db, "wake-times")
	for _, r := range sleeps {
		gridExec(t, db, `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id) values('sleep_core',$1,'Watch','hr',$2,'live','ok',$3)`,
			r.Start.Format("2006-01-02 15:04:05 -0700"), r.Duration().Hours(), record)
	}
	if err := db.refreshDeviceNights(t.Context(), day.Format(isoDate), day.AddDate(0, 0, 1).Format(isoDate)); err != nil {
		t.Fatal(err)
	}
	wake, onset, imputed, _, err := db.WakeTimeForDateContext(t.Context(), day.Format(isoDate), day.Location())
	if err != nil {
		t.Fatal(err)
	}
	return wake, onset, imputed
}

// The wake and onset of a date with late nights, and what must not pass for one.
func TestWakeTimesLateNight(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	d := time.Date(2026, 5, 13, 0, 0, 0, 0, time.UTC)
	run := func(fromHour, toHour float64) sleepSegment {
		at := func(h float64) time.Time { return d.Add(time.Duration(h * float64(time.Hour))) }
		return sleepSegment{Start: at(fromHour), End: at(toHour)}
	}
	usual := run(24+0.5, 24+8) // the next night, onset 00:30
	for _, c := range []struct {
		name        string
		runs        []sleepSegment
		wake, onset float64
		imputed     bool
	}{
		{"asleep 03:00 to 09:30", []sleepSegment{run(3, 9.5), usual}, 9.5, 0.5, false},
		{"the next night is late", []sleepSegment{run(-1, 7), run(24+3, 24+9.5)}, 7, 3, false},
		{"both late", []sleepSegment{run(3, 9.5), run(24+4, 24+11)}, 9.5, 4, false},
		{"after a night shift, midpoint 10:00", []sleepSegment{run(6, 14), usual}, 14, 0.5, false},
		{"midpoint past noon", []sleepSegment{run(9, 16), usual}, 7, 22, true},
		{"exactly the shortest late night", []sleepSegment{run(6, 9), usual}, 9, 0.5, false},
		{"a morning nap is no night", []sleepSegment{run(8, 10.5), usual}, 7, 22, true},
		{"nor is it the next night", []sleepSegment{run(-1, 7), run(24+8, 24+10.5)}, 7, 22, true},
		{"a morning nap after a night", []sleepSegment{run(-1, 5), run(8, 10.5), usual}, 5, 0.5, false},
		{"a short night beats a shorter nap", []sleepSegment{run(0.01, 2), run(8, 9.5), usual}, 2, 0.5, false},
		{"an evening nap before a late night", []sleepSegment{run(-4, -2.5), run(3, 9.5), usual}, 9.5, 0.5, false},
		{"a short early night still counts", []sleepSegment{run(1, 3), usual}, 3, 0.5, false},
		{"awake for a day and more: a night is missing", []sleepSegment{run(1, 7), run(24+7.5, 24+12)}, 7, 22, true},
		{"the next night is not there yet", []sleepSegment{run(1, 9)}, 9, 22, true},
		{"awake just under a day", []sleepSegment{run(1, 7.5), run(24+7, 24+12)}, 7.5, 7, false},
	} {
		wake, onset, imputed := storedWakeTimes(t, db, c.runs, d)
		if math.Abs(wake-c.wake) > 0.001 || math.Abs(onset-c.onset) > 0.001 || imputed != c.imputed {
			t.Errorf("%s: %v %v imputed=%v, want %v %v imputed=%v", c.name, wake, onset, imputed, c.wake, c.onset, c.imputed)
		}
	}
}

// A night recorded in another offset than the profile's belongs to the local date it ends.
func TestWakeTimesStagesStampedInUTC(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	loc, err := time.LoadLocation("Australia/Brisbane")
	if err != nil {
		t.Fatal(err)
	}
	d := time.Date(2026, 5, 13, 0, 0, 0, 0, loc)
	night := func(day int) sleepSegment {
		return sleepSegment{Start: d.AddDate(0, 0, day).Add(-time.Hour).UTC(), End: d.AddDate(0, 0, day).Add(7 * time.Hour).UTC()}
	}
	wake, onset, imputed := storedWakeTimes(t, db, []sleepSegment{night(0), night(1)}, d)
	if math.Abs(wake-7) > 0.001 || math.Abs(onset-23) > 0.001 || imputed {
		t.Fatalf("%v %v imputed=%v", wake, onset, imputed)
	}
}

// Time awake moves the falling asleep, so it reaches the day before as a stage does.
func TestAwakeStageReachesTheDayBefore(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	got := db.gridPointSpillDates([]MetricPoint{{MetricName: "sleep_awake", Date: "2026-05-13 00:30:00 +0000", Source: "Watch", Units: "hr", Qty: 0.5}})
	if len(got) != 1 || got[0] != "2026-05-12" {
		t.Fatalf("dates %v", got)
	}
}

// On the days the clocks change, noon and "a day later" are read off the clock.
func TestWakeTimesClockChange(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	run := func(month time.Month, d1, h1, m1, d2, h2, m2 int) sleepSegment {
		return sleepSegment{Start: time.Date(2026, month, d1, h1, m1, 0, 0, loc),
			End: time.Date(2026, month, d2, h2, m2, 0, 0, loc)}
	}
	mar, oct := time.March, time.October
	for _, c := range []struct {
		name        string
		day         time.Time
		runs        []sleepSegment
		wake, onset float64
		imputed     bool
	}{
		{"spring: 23 h 15 min awake pass the clock time of the wake", time.Date(2026, mar, 28, 0, 0, 0, 0, loc),
			[]sleepSegment{run(mar, 27, 23, 0, 28, 7, 0), run(mar, 29, 7, 15, 29, 11, 15)}, 7, 22, true},
		{"spring: awake just under a day by the clock", time.Date(2026, mar, 28, 0, 0, 0, 0, loc),
			[]sleepSegment{run(mar, 27, 23, 0, 28, 7, 0), run(mar, 29, 6, 45, 29, 11, 0)}, 7, 6.75, false},
		{"autumn: 24 h 30 min awake end before the clock time of the wake", time.Date(2026, oct, 24, 0, 0, 0, 0, loc),
			[]sleepSegment{run(oct, 23, 23, 0, 24, 7, 0), run(oct, 25, 6, 30, 25, 11, 0)}, 7, 6.5, false},
		{"spring: midpoint 12:30 is past noon", time.Date(2026, mar, 29, 0, 0, 0, 0, loc),
			[]sleepSegment{run(mar, 29, 10, 30, 29, 14, 30), run(mar, 30, 0, 30, 30, 8, 0)}, 7, 22, true},
		{"autumn: midpoint 11:30 is before noon", time.Date(2026, oct, 25, 0, 0, 0, 0, loc),
			[]sleepSegment{run(oct, 25, 9, 30, 25, 13, 30), run(oct, 26, 0, 30, 26, 8, 0)}, 13.5, 0.5, false},
	} {
		wake, onset, imputed := storedWakeTimes(t, db, c.runs, c.day)
		if math.Abs(wake-c.wake) > 0.001 || math.Abs(onset-c.onset) > 0.001 || imputed != c.imputed {
			t.Errorf("%s: %v %v imputed=%v, want %v %v imputed=%v", c.name, wake, onset, imputed, c.wake, c.onset, c.imputed)
		}
	}
}

func TestMergeSegments_BridgesShortAwake(t *testing.T) {
	loc := time.UTC
	base := time.Date(2026, 5, 13, 1, 0, 0, 0, loc)
	// Two segments with 20-min gap (mid-night arousal) — should merge.
	a := sleepSegment{Start: base, End: base.Add(3 * time.Hour)}
	b := sleepSegment{Start: base.Add(3*time.Hour + 20*time.Minute), End: base.Add(7 * time.Hour)}
	merged := mergeSegments([]sleepSegment{a, b}, mergeTolerance)
	if len(merged) != 1 {
		t.Fatalf("expected 1 merged run, got %d", len(merged))
	}
	if merged[0].Start != a.Start || merged[0].End != b.End {
		t.Fatalf("merge endpoints wrong: got %v..%v want %v..%v",
			merged[0].Start, merged[0].End, a.Start, b.End)
	}
}

func TestMergeSegments_DoesNotBridgeLongGap(t *testing.T) {
	loc := time.UTC
	base := time.Date(2026, 5, 13, 1, 0, 0, 0, loc)
	// 90-min gap exceeds mergeTolerance — must stay split.
	a := sleepSegment{Start: base, End: base.Add(2 * time.Hour)}
	b := sleepSegment{Start: base.Add(3*time.Hour + 30*time.Minute), End: base.Add(6 * time.Hour)}
	merged := mergeSegments([]sleepSegment{a, b}, mergeTolerance)
	if len(merged) != 2 {
		t.Fatalf("expected 2 separate runs, got %d", len(merged))
	}
}

func TestMergeSegments_OverlappingAndUnsorted(t *testing.T) {
	loc := time.UTC
	base := time.Date(2026, 5, 13, 0, 0, 0, 0, loc)
	a := sleepSegment{Start: base.Add(1 * time.Hour), End: base.Add(3 * time.Hour)}
	b := sleepSegment{Start: base.Add(2 * time.Hour), End: base.Add(4 * time.Hour)} // overlaps a
	c := sleepSegment{Start: base, End: base.Add(2 * time.Hour)}                    // overlaps a from before
	merged := mergeSegments([]sleepSegment{a, b, c}, mergeTolerance)
	if len(merged) != 1 {
		t.Fatalf("overlapping segs should collapse to 1, got %d", len(merged))
	}
	if merged[0].Start != c.Start || merged[0].End != b.End {
		t.Fatalf("merge envelope wrong: got %v..%v want %v..%v", merged[0].Start, merged[0].End, c.Start, b.End)
	}
}

func TestPickWinningSource_AppleOverRing(t *testing.T) {
	totals := map[string]float64{
		"Alexey's Apple Watch Ultra": 7.5,
		"RingConn":                   8.2,
	}
	if got := pickWinningSource(nil, totals); got != "Alexey's Apple Watch Ultra" {
		t.Fatalf("Apple Watch must win over RingConn, got %q", got)
	}
}

func TestPickWinningSource_AppleSubHourFalls(t *testing.T) {
	// Apple Watch with <1h is wisp — RingConn with real night wins.
	totals := map[string]float64{
		"Alexey's Apple Watch Ultra": 0.4,
		"RingConn":                   7.9,
	}
	if got := pickWinningSource(nil, totals); got != "RingConn" {
		t.Fatalf("RingConn should win over watch wisp, got %q", got)
	}
}

func TestPickWinningSource_FallbackHighest(t *testing.T) {
	totals := map[string]float64{
		"SomeRandomApp": 6.0,
		"Other":         2.0,
	}
	if got := pickWinningSource(nil, totals); got != "SomeRandomApp" {
		t.Fatalf("highest-hours fallback should win, got %q", got)
	}
}

func TestPickWinningSource_Empty(t *testing.T) {
	if got := pickWinningSource(nil, nil); got != "" {
		t.Fatalf("empty input should return empty, got %q", got)
	}
}

func TestHourOfDay(t *testing.T) {
	loc := time.UTC
	cases := []struct {
		t    time.Time
		want float64
	}{
		{time.Date(2026, 5, 13, 7, 30, 0, 0, loc), 7.5},
		{time.Date(2026, 5, 13, 0, 0, 0, 0, loc), 0.0},
		{time.Date(2026, 5, 13, 23, 59, 0, 0, loc), 23.0 + 59.0/60.0},
	}
	for _, c := range cases {
		got := hourOfDay(c.t)
		if math.Abs(got-c.want) > 1e-9 {
			t.Errorf("hourOfDay(%v) = %v, want %v", c.t, got, c.want)
		}
	}
}
