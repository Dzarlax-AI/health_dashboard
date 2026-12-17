package storage

import "testing"

func TestDeriveReportScheduleFollowsRhythm(t *testing.T) {
	cases := []struct {
		name                          string
		wake                          int
		wakeOK                        bool
		bed                           int
		bedOK                         bool
		morning, evening, start, stop int
	}{
		{name: "fallbacks", morning: 8, evening: 21, start: 9, stop: 21},
		{name: "wake and bedtime", wake: 7*60 + 40, wakeOK: true, bed: 23*60 + 30, bedOK: true, morning: 7, evening: 22, start: 8, stop: 22},
		{name: "wake on the hour", wake: 9 * 60, wakeOK: true, bed: 23 * 60, bedOK: true, morning: 9, evening: 22, start: 9, stop: 22},
		{name: "bedtime after midnight stays on its day", wake: 10 * 60, wakeOK: true, bed: 24*60 + 45, bedOK: true, morning: 10, evening: 23, start: 10, stop: 23},
		{name: "early bedtime keeps the floor", wake: 5 * 60, wakeOK: true, bed: 19 * 60, bedOK: true, morning: 5, evening: 19, start: 5, stop: 19},
		{name: "bedtime only", bed: 22 * 60, bedOK: true, morning: 8, evening: 21, start: 9, stop: 21},
		{name: "night-shift wake keeps the fixed morning", wake: 21 * 60, wakeOK: true, bed: 23 * 60, bedOK: true, morning: 8, evening: 22, start: 21, stop: 22},
		{name: "morning never depends on bedtime", wake: 19*60 + 30, wakeOK: true, bed: 19*60 + 30, bedOK: true, morning: 8, evening: 19, start: 9, stop: 21},
		{name: "wake at the evening hour never shares it", wake: 22*60 + 30, wakeOK: true, bed: 23 * 60, bedOK: true, morning: 8, evening: 22, start: 9, stop: 21},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DeriveReportSchedule(tc.wake, tc.wakeOK, tc.bed, tc.bedOK)
			if got.MorningHour != tc.morning || got.EveningHour != tc.evening || got.DaytimeStartHour != tc.start || got.DaytimeEndHour != tc.stop {
				t.Fatalf("got morning %d evening %d daytime %d-%d, want %d %d %d-%d", got.MorningHour, got.EveningHour, got.DaytimeStartHour, got.DaytimeEndHour, tc.morning, tc.evening, tc.start, tc.stop)
			}
			if got.TypicalWakeOK != tc.wakeOK {
				t.Fatalf("TypicalWakeOK = %v", got.TypicalWakeOK)
			}
		})
	}
}

func TestTypicalBedtimeFromOnsetsWrapsMidnight(t *testing.T) {
	if _, ok := typicalBedtimeFromOnsets([]float64{23, 23, 23, 23, 23, 23}); ok {
		t.Fatal("six nights must not be enough")
	}
	// 23:00 and 00:30 nights: the median is read across midnight, not at noon.
	got, ok := typicalBedtimeFromOnsets([]float64{23, 23.5, 0.5, 0.5, 0.25, 23.75, 1})
	if !ok || got != 24*60+15 {
		t.Fatalf("got %d ok=%v, want %d", got, ok, 24*60+15)
	}
}
