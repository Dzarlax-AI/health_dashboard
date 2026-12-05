package storage

import (
	"log"
	"time"
)

// dropImplausiblePoints is the lowest-layer guard for raw metric points: every
// writer into metric_points (or its import staging) passes its batch through
// it, so a path that bypasses the receiver's parser still cannot store a point
// dated before EarliestPlausibleHealthDate. The rest of the batch is kept. It
// deliberately is not a database constraint: a constraint would fail whole
// uploads on any path that was missed. The input slice is returned unchanged
// when nothing is dropped.
func dropImplausiblePoints(points []MetricPoint, writer string) []MetricPoint {
	dropped := 0
	for _, p := range points {
		if IsImplausibleMetricTime(p.Date) {
			dropped++
		}
	}
	if dropped == 0 {
		return points
	}
	kept := make([]MetricPoint, 0, len(points)-dropped)
	for _, p := range points {
		if !IsImplausibleMetricTime(p.Date) {
			kept = append(kept, p)
		}
	}
	log.Printf("[QUALITY] %s skipped %d of %d points dated before %s", writer, dropped, len(points), EarliestPlausibleHealthDate)
	return kept
}

// IsImplausibleMetricTime is the one predicate for a metric point timestamp, shared
// by the receiver and every point writer: true only when the whole value is a
// well-formed ingest timestamp (ValidateIngestMetricTime) dated before
// EarliestPlausibleHealthDate. A malformed value, such as "1970-01-01junk", is
// not judged and keeps whatever behaviour it had before the cutoff existed. The
// cheap 10-character prefix check runs first so contemporary timestamps never
// pay for the full parse.
func IsImplausibleMetricTime(ts string) bool {
	return IsBeforeEarliestPlausibleHealthDate(ts) && ValidateIngestMetricTime(ts) == nil
}

// IsBeforeEarliestPlausibleHealthDay is IsBeforeEarliestPlausibleHealthDate for
// a pure date field (a wake date): the whole value must be an exact calendar
// date. Anything else, such as "1970-01-01junk", is not judged and reaches the
// caller's strict validation.
func IsBeforeEarliestPlausibleHealthDay(day string) bool {
	parsed, err := time.Parse(isoDate, day)
	return err == nil && parsed.Format(isoDate) == day && day < EarliestPlausibleHealthDate
}

// skipImplausibleSleepDate reports whether a sleep coverage or episode write
// must be skipped, logging the skip: its wake day (a pure date) or any of the
// given timestamps is before EarliestPlausibleHealthDate.
func skipImplausibleSleepDate(writer, wakeDay string, timestamps ...string) bool {
	if IsBeforeEarliestPlausibleHealthDay(wakeDay) {
		log.Printf("[QUALITY] %s skipped 1 write dated %q before %s", writer, wakeDay, EarliestPlausibleHealthDate)
		return true
	}
	for _, date := range timestamps {
		if IsBeforeEarliestPlausibleHealthDate(date) {
			log.Printf("[QUALITY] %s skipped 1 write dated %q before %s", writer, date, EarliestPlausibleHealthDate)
			return true
		}
	}
	return false
}
