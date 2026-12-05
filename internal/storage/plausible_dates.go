package storage

import "log"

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
		if IsBeforeEarliestPlausibleHealthDate(p.Date) {
			dropped++
		}
	}
	if dropped == 0 {
		return points
	}
	kept := make([]MetricPoint, 0, len(points)-dropped)
	for _, p := range points {
		if !IsBeforeEarliestPlausibleHealthDate(p.Date) {
			kept = append(kept, p)
		}
	}
	log.Printf("[QUALITY] %s skipped %d of %d points dated before %s", writer, dropped, len(points), EarliestPlausibleHealthDate)
	return kept
}

// skipImplausibleSleepDate reports whether a sleep coverage or episode write
// dated before EarliestPlausibleHealthDate must be skipped, logging the skip.
func skipImplausibleSleepDate(writer string, dates ...string) bool {
	for _, date := range dates {
		if IsBeforeEarliestPlausibleHealthDate(date) {
			log.Printf("[QUALITY] %s skipped 1 write dated %q before %s", writer, date, EarliestPlausibleHealthDate)
			return true
		}
	}
	return false
}
