package storage

import (
	"fmt"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// WeeklyQualityStats summarises data-quality findings over a window. Used by
// the weekly Telegram digest and by /api/admin/quality-audit (week view).
type WeeklyQualityStats struct {
	Days               int            `json:"days"`
	Impossible         map[string]int `json:"impossible"`      // metric → count flagged in window
	Suspect            map[string]int `json:"suspect"`         // metric → count flagged in window
	MissedSleepNights  []string       `json:"missed_nights"`   // YYYY-MM-DD
	WatchOffHoursTotal int            `json:"watch_off_hours"` // HRV/RHR silence aggregated
}

// HasFindings is true when there's anything worth reporting. The weekly digest
// uses this to suppress empty reports.
func (s WeeklyQualityStats) HasFindings() bool {
	return len(s.Impossible) > 0 || len(s.Suspect) > 0 ||
		len(s.MissedSleepNights) > 0 || s.WatchOffHoursTotal > 0
}

// WeeklyQualityReport gathers all data-quality findings over the trailing
// `days` days. Read-only; safe to call any time. The counts, the missed nights
// and the watch-off hours come from the dbt macro weekly_data_quality_v1; Go
// only reads its rows.
func (s *DB) WeeklyQualityReport(days int) (WeeklyQualityStats, error) {
	return s.weeklyQualityReportAt(days, time.Now())
}

// weeklyQualityReportAt is WeeklyQualityReport as of now. The night days are
// counted back from the server-local date of now (tenants live in one timezone).
func (s *DB) weeklyQualityReportAt(days int, now time.Time) (WeeklyQualityStats, error) {
	if days <= 0 {
		days = 7
	}
	stats := WeeklyQualityStats{
		Days:       days,
		Impossible: map[string]int{},
		Suspect:    map[string]int{},
	}
	ctx, cancel := queryCtx()
	defer cancel()

	rows, err := s.pool.Query(ctx, dbtmetrics.WeeklyDataQualitySQL(), now, now.Format(time.DateOnly), days)
	if err != nil {
		return stats, fmt.Errorf("weekly quality: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, key string
		var n *int
		if err := rows.Scan(&kind, &key, &n); err != nil {
			return stats, fmt.Errorf("weekly quality scan: %w", err)
		}
		switch kind {
		case "impossible":
			stats.Impossible[key] = *n
		case "suspect":
			stats.Suspect[key] = *n
		case "missed_night":
			stats.MissedSleepNights = append(stats.MissedSleepNights, key)
		case "watch_off_hours":
			stats.WatchOffHoursTotal = *n
		}
	}
	if err := rows.Err(); err != nil {
		return stats, fmt.Errorf("weekly quality iterate: %w", err)
	}
	return stats, nil
}
