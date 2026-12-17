package main

import (
	"testing"
	"time"

	"health-receiver/internal/notify"
)

func TestReportMovedBehindNowSendsTodayInsteadOfSkipping(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	cfg := notify.Config{Timezone: "Europe/Belgrade", MorningWeekdayHour: 7, MorningWeekendHour: 7, EveningWeekdayHour: 20, EveningWeekendHour: 20}
	now := time.Date(2026, 12, 17, 20, 1, 0, 0, loc)
	waitingFor := time.Date(2026, 12, 17, 21, 0, 0, 0, loc)
	if !reportMovedBehindNow(now, waitingFor, false, cfg) {
		t.Fatal("evening moved from 21:00 to 20:00 at 20:01 must be sent now")
	}
	// Moved earlier but still ahead of now: keep waiting on the new time.
	if reportMovedBehindNow(time.Date(2026, 12, 17, 19, 30, 0, 0, loc), waitingFor, false, cfg) {
		t.Fatal("evening still ahead must not fire early")
	}
	// Waiting for tomorrow's report: nothing is sent today.
	if reportMovedBehindNow(now, waitingFor.AddDate(0, 0, 1), false, cfg) {
		t.Fatal("a report of another day must not fire")
	}
	if !reportMovedBehindNow(time.Date(2026, 12, 17, 7, 30, 0, 0, loc), time.Date(2026, 12, 17, 8, 0, 0, 0, loc), true, cfg) {
		t.Fatal("morning moved from 08:00 to 07:00 at 07:30 must be sent now")
	}
}
