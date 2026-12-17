package storage

import (
	"context"
	"sort"
	"sync"
	"time"
)

// TypicalBedtimeNights is how many recent nights the typical bedtime reads,
// and TypicalBedtimeMinNights how many of them must have a measured onset.
const (
	TypicalBedtimeNights    = 14
	TypicalBedtimeMinNights = 7
)

// typicalBedtimeCache keeps one answer per profile handle and local day: the
// report scheduler reads the schedule every minute, the nights behind it
// change once a day. It lives on the DB, so it goes away with the handle.
type typicalBedtimeCache struct {
	mu      sync.Mutex
	day     string
	zone    string
	minutes int
	ok      bool
}

// TypicalBedtimeContext is the median sleep onset of the profile's recent
// nights, in minutes after local midnight; an onset after midnight counts as
// the same evening (00:30 is 24·60+30). It reads the onset of the night that
// starts on each of the TypicalBedtimeNights days before yesterday, the same
// main-sleep rule the stress and HR-coverage windows use (WakeTimesForDatesContext);
// nights without a measured onset are skipped. ok is false with fewer than
// TypicalBedtimeMinNights measured nights or on a read error, so callers keep
// their fixed fallback.
func (s *DB) TypicalBedtimeContext(ctx context.Context, now time.Time, loc *time.Location) (minutes int, ok bool) {
	if s == nil {
		return 0, false
	}
	if loc == nil {
		loc = time.UTC
	}
	local := now.In(loc)
	day, zone := local.Format(time.DateOnly), loc.String()
	cache := &s.typicalBedtime
	cache.mu.Lock()
	if cache.day == day && cache.zone == zone {
		minutes, ok = cache.minutes, cache.ok
		cache.mu.Unlock()
		return minutes, ok
	}
	cache.mu.Unlock()
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	dates := make([]time.Time, 0, TypicalBedtimeNights)
	// The night starting on day d is the onset of WakeTimes for d. Last night
	// (starting yesterday) is left out: it may still be arriving, and a value
	// that changed during the day could move the evening report. So the
	// answer is the same whenever during the day it is first read.
	for i := TypicalBedtimeNights + 1; i >= 2; i-- {
		dates = append(dates, today.AddDate(0, 0, -i))
	}
	resolved, err := s.WakeTimesForDatesContext(ctx, dates, loc)
	if err != nil {
		// Not cached: a transient failure is retried on the next read.
		return 0, false
	}
	onsets := make([]float64, 0, len(resolved))
	for _, day := range resolved {
		if !day.Imputed {
			onsets = append(onsets, day.OnsetHour)
		}
	}
	minutes, ok = typicalBedtimeFromOnsets(onsets)
	cache.mu.Lock()
	// A read for another day (a past date) never replaces today's answer.
	if cache.day == "" || day >= cache.day || zone != cache.zone {
		cache.day, cache.zone, cache.minutes, cache.ok = day, zone, minutes, ok
	}
	cache.mu.Unlock()
	return minutes, ok
}

// typicalBedtimeFromOnsets is the median of onset hours of day, an onset
// before noon read as after midnight of the same evening.
func typicalBedtimeFromOnsets(onsets []float64) (int, bool) {
	if len(onsets) < TypicalBedtimeMinNights {
		return 0, false
	}
	minutes := make([]int, 0, len(onsets))
	for _, hour := range onsets {
		m := int(hour*60 + 0.5)
		if m < 12*60 {
			m += 24 * 60
		}
		minutes = append(minutes, m)
	}
	sort.Ints(minutes)
	return minutes[len(minutes)/2], true
}
