package notify

import (
	"testing"
	"time"

	"health-receiver/internal/storage"
)

func TestMorningGate(t *testing.T) {
	t0 := time.Date(2026, 5, 18, 9, 0, 0, 0, time.UTC)
	cap := time.Date(2026, 5, 18, 11, 0, 0, 0, time.UTC)
	cases := []struct {
		name              string
		now               time.Time
		sleepSettled      bool
		hasCheckin        bool
		checkinStatus     string
		reportAlreadySent bool
		checkinEnabled    bool
		want              MorningAction
	}{
		{"wake not ready before cap", t0, false, false, "", false, true, MorningActionWait},
		{"wake ready, no check-in", t0, true, false, "", false, true, MorningActionSendReport},
		{"wake ready, unanswered check-in", t0, true, true, storage.CheckinStatusPrompted, false, true, MorningActionSendReport},
		{"wake ready, answered check-in", t0, true, true, storage.CheckinStatusAnswered, false, true, MorningActionSendReport},
		{"past cap, wake not ready", t0.Add(3 * time.Hour), false, true, storage.CheckinStatusPrompted, false, true, MorningActionForce},
		{"past cap, answered check-in", t0.Add(3 * time.Hour), true, true, storage.CheckinStatusAnswered, false, true, MorningActionForce},
		{"already sent", t0, true, true, storage.CheckinStatusAnswered, true, true, MorningActionNoop},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DecideMorningAction(MorningGateInputs{
				Now:               tc.now,
				Cap:               cap,
				WakeReady:         tc.sleepSettled,
				HasCheckin:        tc.hasCheckin,
				CheckinStatus:     tc.checkinStatus,
				ReportAlreadySent: tc.reportAlreadySent,
				CheckinEnabled:    tc.checkinEnabled,
			})
			if got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}

func TestCheckinWindows(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	prompted := time.Date(2026, 10, 1, 14, 0, 0, 0, loc)
	row := &storage.CheckinRow{Date: "2026-10-01", Status: storage.CheckinStatusPrompted, PromptedAt: prompted, ExpiresAt: prompted.Add(9 * time.Minute)}
	if got := CheckinPromptExpiry(prompted); !got.Equal(prompted.Add(2 * time.Hour)) {
		t.Fatalf("expiry=%s", got)
	}
	if !CheckinPending(row, prompted.Add(90*time.Minute)) || CheckinPending(row, prompted.Add(2*time.Hour)) {
		t.Fatal("pending should follow the original two-hour window")
	}
	row.Status = storage.CheckinStatusExpired
	if !CheckinPending(row, prompted.Add(time.Hour)) {
		t.Fatal("expired unanswered row should still suppress ancillary prompts")
	}
	row.Status = storage.CheckinStatusPrompted
	row.PromptedAt = time.Date(2026, 9, 30, 19, 30, 0, 0, loc)
	if CheckinReminderDue(row, time.Date(2026, 10, 1, 1, 0, 0, 0, loc), loc) {
		t.Fatal("prompt from a previous local day must not qualify")
	}
	row.PromptedAt = prompted
	for _, tc := range []struct {
		name string
		at   time.Time
		want bool
	}{
		{"before hour", prompted.Add(time.Hour - time.Second), false},
		{"at hour", prompted.Add(time.Hour), true},
		{"four hours", prompted.Add(4 * time.Hour), true},
		{"after four hours", prompted.Add(4*time.Hour + time.Second), false},
		{"after 20", time.Date(2026, 10, 1, 20, 0, 0, 0, loc), false},
		{"next day", time.Date(2026, 10, 2, 8, 0, 0, 0, loc), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CheckinReminderDue(row, tc.at, loc); got != tc.want {
				t.Fatalf("due=%v, want %v", got, tc.want)
			}
		})
	}
	row.AnsweredAt = prompted.Add(30 * time.Minute)
	if CheckinReminderDue(row, prompted.Add(90*time.Minute), loc) || CheckinPending(row, prompted.Add(90*time.Minute)) {
		t.Fatal("answered row must stop reminders and suppression")
	}
}

func TestMorningGateWaitsForMissingNightPastAdaptiveCap(t *testing.T) {
	loc := time.UTC
	cap := time.Date(2026, 12, 7, 10, 30, 0, 0, loc)
	late := time.Date(2026, 12, 7, 14, 0, 0, 0, loc)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 7, h, m, 0, 0, loc) }
	cases := []struct {
		name     string
		now      time.Time
		ready    bool
		awaiting bool
		want     MorningAction
	}{
		{"regular recorder, no night, at adaptive cap", at(10, 31), false, true, MorningActionWait},
		{"regular recorder, no night, late cap reached", at(14, 0), false, true, MorningActionForce},
		{"rare recorder keeps old force at cap", at(10, 31), false, false, MorningActionForce},
		{"night arrived and wake ready past adaptive cap", at(11, 5), true, false, MorningActionForce},
		{"before cap, no night still waits", at(10, 0), false, true, MorningActionWait},
		{"ready wake but no dated night waits", at(10, 0), true, true, MorningActionWait},
		{"before cap, ready sends", at(10, 0), true, false, MorningActionSendReport},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DecideMorningAction(MorningGateInputs{Now: tc.now, Cap: cap, WakeReady: tc.ready, AwaitingNight: tc.awaiting, NightWaitCap: late})
			if got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
	if got := DecideMorningAction(MorningGateInputs{Now: at(11, 0), Cap: cap, AwaitingNight: true, NightWaitCap: late, ReportAlreadySent: true}); got != MorningActionNoop {
		t.Fatalf("sent report must stay noop, got %s", got)
	}
}

func TestNightAwaited(t *testing.T) {
	old := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		recorded bool
		status   storage.MorningWakeStatus
		want     bool
	}{
		{"no dated night, no wake candidate", false, storage.MorningWakeStatus{Reason: "no_data"}, true},
		{"no dated night although wake is ready", false, storage.MorningWakeStatus{Ready: true, Reason: "confirmed"}, true},
		{"night recorded, wake detector found no candidate", true, storage.MorningWakeStatus{Reason: "no_data"}, false},
		{"night recorded and ready", true, storage.MorningWakeStatus{Ready: true}, false},
		{"new input hash with an old receipt is still writing", true, storage.MorningWakeStatus{Reason: "still_writing", LatestIngest: old}, true},
		{"settled but awaiting activity", true, storage.MorningWakeStatus{Reason: "awaiting_activity", LatestIngest: old}, false},
	}
	for _, tc := range cases {
		if got := NightAwaited(tc.recorded, tc.status); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestMorningWaitDoesNotDelayCheckin(t *testing.T) {
	cap := time.Date(2026, 12, 7, 10, 30, 0, 0, time.UTC)
	in := MorningGateInputs{Now: cap.Add(time.Minute), Cap: cap, AwaitingNight: true, NightWaitCap: cap.Add(3*time.Hour + 30*time.Minute)}
	if DecideMorningAction(in) != MorningActionWait {
		t.Fatal("report must wait")
	}
	if !MorningCheckinEligible(in) {
		t.Fatal("check-in keeps the adaptive-cap eligibility")
	}
	in.Now = cap.Add(-time.Hour)
	if MorningCheckinEligible(in) {
		t.Fatal("check-in must still wait for wake or the cap")
	}
	in.Now, in.WakeReady = cap.Add(-time.Hour), true
	if !MorningCheckinEligible(in) || DecideMorningAction(in) != MorningActionWait {
		t.Fatal("ready wake without a night: check-in eligible, report waits")
	}
}

func TestMorningNightWaitCapIgnoresAdaptiveCap(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Belgrade")
	cfg := Config{Timezone: "Europe/Belgrade", MorningWeekdayHour: 10, MorningWeekendHour: 12, TypicalWakeOK: true, TypicalWakeHour: 9, TypicalWakeMinute: 30}
	now := time.Date(2026, 12, 7, 10, 40, 0, 0, loc) // Monday
	if got := cfg.MorningCapTime(now); !got.Equal(time.Date(2026, 12, 7, 10, 30, 0, 0, loc)) {
		t.Fatalf("adaptive cap=%s", got)
	}
	if got := cfg.MorningNightWaitCap(now); !got.Equal(time.Date(2026, 12, 7, 14, 0, 0, 0, loc)) {
		t.Fatalf("night wait cap=%s", got)
	}
	// A late typical wake never makes the wait cap earlier than the cap.
	cfg.TypicalWakeHour = 15
	if got := cfg.MorningNightWaitCap(now); !got.Equal(cfg.MorningCapTime(now)) {
		t.Fatalf("wait cap %s must not precede cap %s", got, cfg.MorningCapTime(now))
	}
}

func TestRegularNightRecorderRule(t *testing.T) {
	for n, want := range map[int]bool{0: false, 7: false, 8: true, 14: true} {
		if got := storage.RegularNightRecorder(n); got != want {
			t.Errorf("%d nights: got %v want %v", n, got, want)
		}
	}
}

func TestRecentSegmentNightKeepsWaitingUntilLateCap(t *testing.T) {
	loc := time.UTC
	cap := time.Date(2026, 12, 7, 10, 30, 0, 0, loc)
	late := time.Date(2026, 12, 7, 14, 0, 0, 0, loc)
	// A partial night landed just after the adaptive cap: the newest segment
	// ended 5 minutes ago, so the detector says recent_segment (it checks the
	// age before the input-change quiet window).
	status := storage.MorningWakeStatus{Reason: "recent_segment"}
	decide := func(now time.Time) MorningAction {
		return DecideMorningAction(MorningGateInputs{Now: now, Cap: cap, NightWaitCap: late, AwaitingNight: NightAwaited(true, status)})
	}
	if got := decide(cap.Add(5 * time.Minute)); got != MorningActionWait {
		t.Fatalf("after the adaptive cap: got %s", got)
	}
	if got := decide(late); got != MorningActionForce {
		t.Fatalf("at the late cap: got %s", got)
	}
	if got := decide(late.Add(time.Minute)); got != MorningActionForce {
		t.Fatalf("after the late cap: got %s", got)
	}
}
