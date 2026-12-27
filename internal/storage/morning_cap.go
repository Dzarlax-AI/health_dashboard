package storage

import (
	"context"
	"time"
)

// MorningCapInputs are the settings the morning cap of a profile is derived
// from. The scheduler (notify.Config.MorningCapTime) and the insight_day
// "waiting for sleep" cutoff share this one rule.
type MorningCapInputs struct {
	Loc                        *time.Location
	WeekdayHour, WeekendHour   int
	CapHour                    int
	TypicalWakeOK              bool
	TypicalHour, TypicalMinute int
}

// MorningCapTime resolves the configured or adaptive deadline of the day of now
// (in Loc): an hour past the typical wake time when known (clamped to 23:00),
// else the configured cap hour, else the morning hour + 4 with a floor of 11.
// The typical wake time is the published insight_day/2 value when there is one,
// else the Go median (DB.TypicalWakeContext).
func MorningCapTime(in MorningCapInputs, now time.Time) time.Time {
	loc := in.Loc
	if loc == nil {
		loc = time.UTC
	}
	now = now.In(loc)
	if in.TypicalWakeOK {
		t := time.Date(now.Year(), now.Month(), now.Day(), in.TypicalHour, in.TypicalMinute, 0, 0, loc).Add(60 * time.Minute)
		if t.Year() != now.Year() || t.Month() != now.Month() || t.Day() != now.Day() {
			t = time.Date(now.Year(), now.Month(), now.Day(), 23, 0, 0, 0, loc)
		}
		return t
	}
	cap := in.CapHour
	if cap <= 0 {
		cap = in.WeekdayHour
		if now.Weekday() == time.Saturday || now.Weekday() == time.Sunday {
			cap = in.WeekendHour
		}
		cap += 4
		if cap < 11 {
			cap = 11
		}
	}
	if cap > 23 {
		cap = 23
	}
	return time.Date(now.Year(), now.Month(), now.Day(), cap, 0, 0, 0, loc)
}

// A profile "records nights regularly" when at least MorningRegularNightsMin of
// its last MorningRegularNightsWindow wake dates before today have a recorded
// night (more than half). Such a profile keeps its morning report waiting for
// a night that has not arrived yet; one that rarely wears the watch does not.
const (
	MorningRegularNightsWindow = 14
	MorningRegularNightsMin    = 8
)

// RegularNightRecorder applies the rule above to a count of recorded wake dates.
func RegularNightRecorder(recordedNights int) bool {
	return recordedNights >= MorningRegularNightsMin
}

// RecordsNightsRegularly reports whether the profile recorded a night on at
// least MorningRegularNightsMin of the MorningRegularNightsWindow wake dates
// before today (a local YYYY-MM-DD). Errors report false: the existing
// "send at the cap" behaviour is the safe fallback.
func (s *DB) RecordsNightsRegularly(ctx context.Context, today string) bool {
	var n int
	err := s.pool.QueryRow(ctx, `
		select count(*) from grid_sleep_days
		 where date < $1::text
		   and date >= to_char(($1::text)::date - $2::int, 'YYYY-MM-DD')
		   and night_hours > 0`, today, MorningRegularNightsWindow).Scan(&n)
	return err == nil && RegularNightRecorder(n)
}

// HasNightForWakeDate reports whether the night of the wake date is on record and over
// (over_at of grid_sleep_days), so a report about it will not change under the reader.
// Errors report true so a failing read never extends a wait.
func (s *DB) HasNightForWakeDate(ctx context.Context, wakeDate string) bool {
	var n int
	err := s.pool.QueryRow(ctx, `select count(*) from grid_sleep_days where date = $1 and night_hours > 0 and over_at <= now()`, wakeDate).Scan(&n)
	return err != nil || n > 0
}

// NightOver reports whether the night of the running date is over at now, or can no
// longer be expected (noon without a night on record).
func (s *DB) NightOver(ctx context.Context, now time.Time) (bool, error) {
	wait, err := s.awakeAt(ctx, now.Format(isoDate), now)
	return err == nil && wait == nil, err
}

// MorningCapAt is the morning cap of the profile for the day of now, from its
// stored notification settings (defaults fill what is not stored).
func (s *DB) MorningCapAt(defaults NotifyConfig, now time.Time) time.Time {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.MorningCapAtContext(ctx, defaults, now)
}

// MorningCapAtContext is MorningCapAt bounded by the caller's ctx.
func (s *DB) MorningCapAtContext(ctx context.Context, defaults NotifyConfig, now time.Time) time.Time {
	cfg := s.GetNotifyConfigContext(ctx, defaults)
	loc := ResolveReportLocation(cfg.Timezone)
	in := MorningCapInputs{Loc: loc, WeekdayHour: cfg.MorningWeekdayHour, WeekendHour: cfg.MorningWeekendHour, CapHour: cfg.MorningCapHour}
	if h, m, ok := s.TypicalWakeContext(ctx, now, loc); ok {
		in.TypicalHour, in.TypicalMinute, in.TypicalWakeOK = h, m, true
	}
	return MorningCapTime(in, now)
}

// MorningClock is the morning schedule of a profile for the day of now: the
// morning cap (past it a missing night yields a verdict, not a wait) and the
// morning report time in minutes after local midnight (nil when unknown), the
// wake time fallback of the night and preliminary verdicts.
type MorningClock struct {
	Cap       time.Time
	ReportMin *int
}

// MorningClockAt is the morning cap and the morning report time of the profile
// for the day of now, from its stored notification settings.
func (s *DB) MorningClockAt(defaults NotifyConfig, now time.Time) MorningClock {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.MorningClockAtContext(ctx, defaults, now)
}

// MorningClockAtContext is MorningClockAt bounded by the caller's ctx.
func (s *DB) MorningClockAtContext(ctx context.Context, defaults NotifyConfig, now time.Time) MorningClock {
	cfg := s.GetNotifyConfigContext(ctx, defaults)
	loc := ResolveReportLocation(cfg.Timezone)
	// Only the morning hour is needed: no bedtime read for (past) dates.
	wakeMin, wakeOK := 0, false
	if h, m, ok := s.TypicalWakeContext(ctx, now, loc); ok {
		wakeMin, wakeOK = h*60+m, true
	}
	hour := DeriveReportSchedule(wakeMin, wakeOK, 0, false).MorningHour
	clock := MorningClock{Cap: s.MorningCapAtContext(ctx, defaults, now)}
	if hour >= 0 && hour < 24 {
		minutes := hour * 60
		clock.ReportMin = &minutes
	}
	return clock
}
