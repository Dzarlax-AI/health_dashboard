package storage

import (
	"testing"
	"time"
)

func TestGridBucketBeforeCut(t *testing.T) {
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	belgrade, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	cut := time.Date(2026, 3, 2, 17, 0, 0, 0, kolkata)
	straddling := cut.Add(-30 * time.Minute) // 16:30 local = 11:00 UTC
	cases := []struct {
		name         string
		start, cut   time.Time
		ended, wants bool
	}{
		{"fractional zone: straddling bucket waits for its end", straddling, cut, false, false},
		{"fractional zone: bucket that ended before the cut counts", straddling.Add(-time.Hour), cut, false, true},
		{"fractional zone: after the awake window every bucket counts", straddling, cut, true, true},
		{"bucket after the cut never counts", cut, cut, true, false},
		{"whole-hour zone: bucket ending at the cut counts", time.Date(2026, 3, 2, 16, 0, 0, 0, belgrade), time.Date(2026, 3, 2, 17, 0, 0, 0, belgrade), false, true},
	}
	for _, c := range cases {
		if got := gridBucketBeforeCut(c.start, c.cut, c.ended); got != c.wants {
			t.Errorf("%s: got %v, want %v", c.name, got, c.wants)
		}
	}
}

func TestGridStressSlotEnd(t *testing.T) {
	kolkata, _ := time.LoadLocation("Asia/Kolkata")
	for _, tc := range []struct{ end, want time.Time }{
		{time.Date(2026, 11, 21, 1, 15, 0, 0, time.UTC), time.Date(2026, 11, 21, 2, 0, 0, 0, time.UTC)},
		{time.Date(2026, 11, 21, 1, 0, 0, 0, time.UTC), time.Date(2026, 11, 21, 1, 0, 0, 0, time.UTC)},
		{time.Date(2026, 11, 21, 6, 0, 0, 0, kolkata), time.Date(2026, 11, 21, 1, 0, 0, 0, time.UTC)},
	} {
		if got := gridStressSlotEnd(tc.end); !got.Equal(tc.want) {
			t.Errorf("gridStressSlotEnd(%s) = %s, want %s", tc.end, got, tc.want)
		}
	}
}
