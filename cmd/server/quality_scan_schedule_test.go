package main

import (
	"testing"
	"time"
)

// The nightly quality scan runs at 03:00 tenant-local on the next calendar
// day, also across both DST transitions, where adding 24h would land at 04:00
// (spring, 23h day) or 02:00 (autumn, 25h day).
func TestNextQualityScanRunIsThreeLocalAcrossDST(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		now  time.Time
		want string
	}{
		{"before spring forward", time.Date(2026, 3, 28, 3, 0, 0, 0, loc), "2026-03-29 03:00 +0200"},
		{"spring forward day", time.Date(2026, 3, 29, 3, 30, 0, 0, loc), "2026-03-30 03:00 +0200"},
		{"night of spring forward, before 03:00", time.Date(2026, 3, 29, 1, 30, 0, 0, loc), "2026-03-29 03:00 +0200"},
		{"before fall back", time.Date(2026, 10, 24, 3, 0, 0, 0, loc), "2026-10-25 03:00 +0100"},
		{"fall back day", time.Date(2026, 10, 25, 3, 0, 1, 0, loc), "2026-10-26 03:00 +0100"},
		{"night of fall back, repeated 02:30", time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC), "2026-10-25 03:00 +0100"},
		{"ordinary evening", time.Date(2026, 12, 8, 22, 0, 0, 0, loc), "2026-12-09 03:00 +0100"},
	}
	for _, tc := range cases {
		got := nextQualityScanRun(tc.now, loc)
		if f := got.Format("2006-01-02 15:04 -0700"); f != tc.want {
			t.Errorf("%s: next run = %s, want %s", tc.name, f, tc.want)
		}
		if !got.After(tc.now) {
			t.Errorf("%s: next run %s is not after now %s", tc.name, got, tc.now)
		}
	}

	// Consecutive runs from the evening before spring forward to after fall
	// back are each 03:00 local on the next calendar day.
	run := time.Date(2026, 3, 27, 3, 0, 0, 0, loc)
	for i := 0; i < 220; i++ {
		next := nextQualityScanRun(run, loc)
		if next.Hour() != 3 || next.Minute() != 0 {
			t.Fatalf("run after %s at %s, want 03:00 local", run, next)
		}
		if want := run.AddDate(0, 0, 1).Format(time.DateOnly); next.Format(time.DateOnly) != want {
			t.Fatalf("run after %s on %s, want %s", run, next.Format(time.DateOnly), want)
		}
		run = next
	}
}
