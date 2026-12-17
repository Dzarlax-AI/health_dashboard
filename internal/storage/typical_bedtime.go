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

type typicalBedtimeEntry struct {
	minutes int
	ok      bool
}

// typicalBedtimeCache keeps one answer per profile and local day: the report
// scheduler reads the schedule every minute, the nights behind it change once
// a day.
var typicalBedtimeCache sync.Map // key: typicalBedtimeKey

type typicalBedtimeKey struct {
	db   *DB
	day  string
	zone string
}

// TypicalBedtimeContext is the median sleep onset of the profile's recent
// nights, in minutes after local midnight; an onset after midnight counts as
// the same evening (00:30 is 24·60+30). It reads the onset of the night that
// starts on each of the TypicalBedtimeNights days before today, the same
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
	key := typicalBedtimeKey{db: s, day: local.Format(time.DateOnly), zone: loc.String()}
	if cached, found := typicalBedtimeCache.Load(key); found {
		entry := cached.(typicalBedtimeEntry)
		return entry.minutes, entry.ok
	}
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	dates := make([]time.Time, 0, TypicalBedtimeNights)
	// The night starting on day d is the onset of WakeTimes for d: nights of
	// the days before today, the latest of which ended this morning.
	for i := TypicalBedtimeNights; i >= 1; i-- {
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
	typicalBedtimeCache.Store(key, typicalBedtimeEntry{minutes: minutes, ok: ok})
	pruneTypicalBedtimeCache(s, key.day)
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

// pruneTypicalBedtimeCache drops this profile's entries of earlier days.
func pruneTypicalBedtimeCache(s *DB, day string) {
	typicalBedtimeCache.Range(func(k, _ any) bool {
		if key := k.(typicalBedtimeKey); key.db == s && key.day != day {
			typicalBedtimeCache.Delete(k)
		}
		return true
	})
}
