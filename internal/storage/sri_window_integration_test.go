package storage

import (
	"fmt"
	"math"
	"testing"
	"time"
)

// sriFixture inserts one sleep_total segment per call (wall-clock local time).
func sriFixture(t *testing.T, db *DB) func(day string, startMinute int, hours float64) {
	t.Helper()
	id := insertTestRawRecord(t, db, "sri-window")
	return func(day string, startMinute int, hours float64) {
		t.Helper()
		stamp := fmt.Sprintf("%s %02d:%02d:30 +0000", day, startMinute/60, startMinute%60)
		if _, err := db.pool.Exec(t.Context(), `insert into metric_points(health_record_id,metric_name,units,date,qty,source,quality)
			values($1,'sleep_total','hr',$2,$3,'Apple Watch','ok')`, id, stamp, hours); err != nil {
			t.Fatal(err)
		}
	}
}

func sriDay(day int) string {
	return time.Date(2026, time.March, day, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
}

func requireSRI(t *testing.T, db *DB, days int, now time.Time, wantNights int, wantSRI float64) {
	t.Helper()
	got, nights, ok := db.computeSRIAt(days, now)
	if !ok || nights != wantNights || math.Abs(got-wantSRI) > 1e-6 {
		t.Fatalf("SRI = %.4f, nights %d, ok %t; want %.4f, %d", got, nights, ok, wantSRI, wantNights)
	}
}

// A skipped day is unknown, not awake: its neighbours must not be compared
// with each other. Start time drifts 20 min per day, so adjacent days differ by
// 40 minutes and a pair spanning the gap would differ by 80.
func TestComputeSRISkippedNightBreaksPairChain(t *testing.T) {
	t.Setenv("REPORT_TZ", "UTC")
	db, cleanup := testDB(t)
	defer cleanup()
	add := sriFixture(t, db)
	for d := 6; d <= 19; d++ {
		if d == 12 {
			continue
		}
		add(sriDay(d), 60+20*(d-6), 7)
	}
	// 13 observed days, 11 calendar-adjacent pairs of 40 mismatching minutes.
	requireSRI(t, db, 14, time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC), 13, 200*(1-40.0/1440)-100)
}

// Today is unfinished: the evening half of tonight's sleep is not recorded yet,
// so including it fabricates ~60 minutes of mismatch every morning.
func TestComputeSRIExcludesPartialCurrentDay(t *testing.T) {
	t.Setenv("REPORT_TZ", "UTC")
	db, cleanup := testDB(t)
	defer cleanup()
	add := sriFixture(t, db)
	for d := 5; d <= 19; d++ { // nightly 23:00-07:00, spilling into the next day
		add(sriDay(d), 23*60, 8)
	}
	requireSRI(t, db, 14, time.Date(2026, 3, 20, 9, 0, 0, 0, time.UTC), 14, 100)
}

// The anchor is the tenant-local date, not the server clock. At 23:30 UTC it is
// already 21 March 12:30 in Auckland, so 20 March is a finished day there.
func TestComputeSRIAnchorFollowsTenantTimezone(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	add := sriFixture(t, db)
	for d := 5; d <= 19; d++ {
		add(sriDay(d), 23*60, 8)
	}
	now := time.Date(2026, 3, 20, 23, 30, 0, 0, time.UTC)
	t.Setenv("REPORT_TZ", "UTC")
	requireSRI(t, db, 14, now, 14, 100)
	// 20 March (spill-only morning, evening unknown) is a completed day in
	// Auckland and differs from 19 March by 60 minutes over 13 pairs.
	t.Setenv("REPORT_TZ", "Pacific/Auckland")
	requireSRI(t, db, 14, now, 14, 200*(1-60.0/(13*1440))-100)
}

// Seven observed days that are not calendar-adjacent leave no pairs to compare.
func TestComputeSRIRequiresAdjacentPairs(t *testing.T) {
	t.Setenv("REPORT_TZ", "UTC")
	db, cleanup := testDB(t)
	defer cleanup()
	add := sriFixture(t, db)
	for d := 6; d <= 18; d += 2 {
		add(sriDay(d), 120, 6)
	}
	if got, n, ok := db.computeSRIAt(14, time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)); ok || n != 7 {
		t.Fatalf("non-adjacent days: sri %.2f nights %d ok %t", got, n, ok)
	}
}

func TestComputeSRIShortMaskBreaksPairChain(t *testing.T) {
	t.Setenv("REPORT_TZ", "UTC")
	db, cleanup := testDB(t)
	defer cleanup()
	add := sriFixture(t, db)
	for d := 6; d <= 19; d++ {
		if d == 12 {
			// Overlapping fragments cover 150 distinct minutes, not four hours.
			add(sriDay(d), 13*60, 2)
			add(sriDay(d), 13*60+30, 2)
			continue
		}
		add(sriDay(d), 60, 3)
	}
	requireSRI(t, db, 14, time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC), 13, 100)
}
