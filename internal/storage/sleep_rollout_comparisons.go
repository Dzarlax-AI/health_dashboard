package storage

import (
	"context"
	"math"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// servedSleepOwnedTotals returns the sleep total of every date in
// [from, through] that the publication's reader owns, exactly as the served
// readers load it (loadReaderSleepWindow). A nil total is an owned date with
// no usable night: a published absence, or a projected date whose result is
// not ready. Dates the reader does not own are absent and keep their legacy
// value. Ownership does not depend on the anchor of the reader window.
func (s *DB) servedSleepOwnedTotals(ctx context.Context, publication SleepRolloutPublication, from, through string) (map[string]*float64, error) {
	owned := make(map[string]*float64)
	for anchor := through; anchor >= from; anchor = subtractDays(anchor, rolloutReadinessBaselineDays+1) {
		blocks, _, err := s.loadReaderSleepWindowBlocks(ctx, anchor, publication)
		if err != nil {
			return nil, err
		}
		for day, block := range blocks {
			if day >= from && day <= anchor {
				owned[day] = block.Total
			}
		}
	}
	return owned, nil
}

// overlayServedSleep replaces the history-reader sleep value of every owned
// date in [from, through] with the served value and marks each date of the
// range with the path that answered it. Unowned dates keep the ordinary
// history-reader value (readinessSourceMaps), the value the legacy readiness
// chart uses. With nothing owned the map is unchanged.
func (s *DB) overlayServedSleep(ctx context.Context, publication SleepRolloutPublication, sleepMap map[string]float64, from, through string) error {
	owned, err := s.servedSleepOwnedTotals(ctx, publication, from, through)
	if err != nil {
		return err
	}
	path := ServingPathServed
	if publication.goProjection != nil {
		path = ServingPathProjection
	}
	for day := through; day >= from; day = subtractDays(day, 1) {
		total, ok := owned[day]
		if !ok {
			s.servingTrace.Mark(day, ServingPathLegacy)
			continue
		}
		s.servingTrace.Mark(day, path)
		// readinessSourceMaps keeps only positive readings; an owned date
		// without one has no sleep, as applyLocalShadowSleep leaves it.
		if total != nil && *total > 0 && isFiniteFloat(*total) {
			sleepMap[day] = *total
		} else {
			delete(sleepMap, day)
		}
	}
	return nil
}

// comparisonMinutes rounds hours to minutes as sleep_duration_comparison_fields
// does; values outside (0, 24] hours are not a night.
func comparisonMinutes(hours *float64) *int {
	if hours == nil || !(*hours > 0 && *hours <= 24) {
		return nil
	}
	minutes := int(math.Floor(*hours*60 + 0.5))
	return &minutes
}

func sameMinutes(a, b *int) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// servedSleepComparisonAgrees reports whether a sleep duration comparison
// tells the same nights as the served reader. The comparison is a fact of
// completed_night_sleep and its dbt reference; it cannot be rebuilt from served
// nights without a new fact model. Instead, every owned date it uses must carry
// the same night: the compared wake date (night or no night) and each night
// the reference actually averaged (its eligible_dates: final, eligible, same
// source, epoch and algorithm). Unowned dates are legacy on both sides.
func (s *DB) servedSleepComparisonAgrees(ctx context.Context, publication SleepRolloutPublication, c *health.SleepDurationComparison) (bool, error) {
	from := subtractDays(c.WakeDate, 30)
	owned, err := s.servedSleepOwnedTotals(ctx, publication, from, c.WakeDate)
	if err != nil || len(owned) == 0 {
		return err == nil, err
	}
	if total, ok := owned[c.WakeDate]; ok && !sameMinutes(comparisonMinutes(total), c.DurationMinutes) {
		return false, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT n.wake_date,n.duration_hours FROM completed_night_sleep n
		WHERE n.wake_date = ANY(COALESCE((SELECT r.eligible_dates FROM (`+
		dbtmetrics.SleepDurationReferenceSQL("completed_night_sleep")+`) r WHERE r.wake_date=$1), ARRAY[]::text[]))`, c.WakeDate)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var day string
		var hours float64
		if err := rows.Scan(&day, &hours); err != nil {
			return false, err
		}
		if total, ok := owned[day]; ok && !sameMinutes(comparisonMinutes(total), comparisonMinutes(&hours)) {
			return false, nil
		}
	}
	return true, rows.Err()
}
