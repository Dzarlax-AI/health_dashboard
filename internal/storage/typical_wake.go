package storage

import (
	"context"
	"time"
)

// GetTypicalWakeTime returns the median waking of the last days nights (typicalWakeMinutes)
// as (hour, minute, true), or (0, 0, false) with fewer than seven, so that callers keep
// their fixed cap.
func (s *DB) GetTypicalWakeTime(days int, locations ...*time.Location) (int, int, bool) {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.GetTypicalWakeTimeContext(ctx, days, locations...)
}

// GetTypicalWakeTimeContext is GetTypicalWakeTime bounded by the caller's ctx.
func (s *DB) GetTypicalWakeTimeContext(ctx context.Context, days int, locations ...*time.Location) (int, int, bool) {
	if days <= 0 {
		days = 14
	}
	loc := time.Local
	if len(locations) > 0 && locations[0] != nil {
		loc = locations[0]
	}
	beforeDate := time.Now().In(loc).Format("2006-01-02")
	minutes, ok, err := typicalWakeMinutes(ctx, s.pool, beforeDate, days, loc)
	if err != nil || !ok {
		return 0, 0, false
	}
	return minutes / 60, minutes % 60, true
}
