package storage

import (
	"testing"
	"time"
)

func TestMorningCapSharedRule(t *testing.T) {
	loc := time.UTC
	mon := time.Date(2026, 12, 7, 6, 0, 0, 0, loc) // Monday
	in := MorningCapInputs{Loc: loc, WeekdayHour: 8, WeekendHour: 9}
	if got := MorningCapTime(in, mon); got.Hour() != 12 {
		t.Fatalf("morning hour 8 + 4 = 12:00, got %v", got)
	}
	in.WeekdayHour = 5
	if got := MorningCapTime(in, mon); got.Hour() != 11 {
		t.Fatalf("floor 11:00, got %v", got)
	}
	in.TypicalWakeOK, in.TypicalHour, in.TypicalMinute = true, 9, 30
	cap := MorningCapTime(in, mon)
	if cap.Hour() != 10 || cap.Minute() != 30 {
		t.Fatalf("typical wake + 1h, got %v", cap)
	}
	for _, c := range []struct {
		now  time.Time
		past bool
	}{{time.Date(2026, 12, 7, 10, 29, 0, 0, loc), false}, {time.Date(2026, 12, 7, 10, 30, 0, 0, loc), true}} {
		if past := !c.now.Before(cap); past != c.past {
			t.Fatalf("now %v past=%v want %v", c.now, past, c.past)
		}
	}
}
