package storage

import (
	"context"
	"time"
)

// Report timing follows the profile's own rhythm, not clock hours the owner
// sets: the morning report is due from the typical wake time, the evening
// report an hour before the typical bedtime, and daytime messages fall between
// the two. The fallbacks hold until enough nights are known.
const (
	FallbackMorningHour      = 8  // no typical wake: morning due at 08:00, cap 12:00
	FallbackEveningHour      = 21 // no typical bedtime: evening report at 21:00
	FallbackDaytimeStartHour = 9
	FallbackDaytimeEndHour   = 21

	EveningBeforeBedtime = 60 * time.Minute
	EarliestEveningHour  = 19
	LatestEveningHour    = 23 // the evening report stays on its own local day
)

// ReportSchedule is the derived report timing for one local day.
type ReportSchedule struct {
	MorningHour      int
	EveningHour      int
	DaytimeStartHour int
	DaytimeEndHour   int

	TypicalWakeHour, TypicalWakeMinute int
	TypicalWakeOK                      bool
	TypicalBedtimeMin                  int // minutes after local midnight; above 1440 is after midnight
	TypicalBedtimeOK                   bool
}

// DeriveReportSchedule turns the typical wake and bedtime (minutes after local
// midnight) into report hours. It is pure so the rule is tested without a
// database.
func DeriveReportSchedule(wakeMin int, wakeOK bool, bedMin int, bedOK bool) ReportSchedule {
	s := ReportSchedule{
		MorningHour:      FallbackMorningHour,
		EveningHour:      FallbackEveningHour,
		DaytimeStartHour: FallbackDaytimeStartHour,
		DaytimeEndHour:   FallbackDaytimeEndHour,
	}
	if wakeOK && wakeMin >= 0 && wakeMin < 24*60 {
		s.TypicalWakeHour, s.TypicalWakeMinute, s.TypicalWakeOK = wakeMin/60, wakeMin%60, true
		s.MorningHour = wakeMin / 60
		// Daytime messages start with the first full hour after waking.
		s.DaytimeStartHour = (wakeMin + 59) / 60
	}
	if bedOK && bedMin >= 12*60 && bedMin < 36*60 {
		s.TypicalBedtimeMin, s.TypicalBedtimeOK = bedMin, true
		evening := (bedMin - int(EveningBeforeBedtime/time.Minute)) / 60
		if evening < EarliestEveningHour {
			evening = EarliestEveningHour
		}
		if evening > LatestEveningHour {
			evening = LatestEveningHour
		}
		s.EveningHour = evening
	}
	// A wake from the earliest evening hour on (night shift) keeps the fixed
	// morning hour, so the two reports never share an hour and the morning
	// hour never depends on the bedtime (MorningClockAt reads no bedtime).
	if s.MorningHour >= EarliestEveningHour {
		s.MorningHour = FallbackMorningHour
	}
	// Daytime messages end when the evening report is due.
	s.DaytimeEndHour = s.EveningHour
	if s.DaytimeStartHour >= s.DaytimeEndHour || s.DaytimeStartHour > 23 {
		s.DaytimeStartHour, s.DaytimeEndHour = FallbackDaytimeStartHour, FallbackDaytimeEndHour
	}
	return s
}

// ReportScheduleContext reads the typical wake (published insight_day value,
// else the Go median) and the typical bedtime, then derives the schedule.
func (s *DB) ReportScheduleContext(ctx context.Context, now time.Time, loc *time.Location) ReportSchedule {
	if loc == nil {
		loc = time.UTC
	}
	wakeMin, wakeOK := 0, false
	if h, m, ok := s.TypicalWakeContext(ctx, now, loc); ok {
		wakeMin, wakeOK = h*60+m, true
	}
	bedMin, bedOK := s.TypicalBedtimeContext(ctx, now, loc)
	return DeriveReportSchedule(wakeMin, wakeOK, bedMin, bedOK)
}

// Apply writes the derived hours into a NotifyConfig, replacing the former
// owner-set clock hours.
func (r ReportSchedule) Apply(cfg NotifyConfig) NotifyConfig {
	cfg.MorningWeekdayHour, cfg.MorningWeekendHour = r.MorningHour, r.MorningHour
	cfg.EveningWeekdayHour, cfg.EveningWeekendHour = r.EveningHour, r.EveningHour
	cfg.DaytimeStartHour, cfg.DaytimeEndHour = r.DaytimeStartHour, r.DaytimeEndHour
	return cfg
}
