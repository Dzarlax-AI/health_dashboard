package storage

import (
	"context"
	"testing"
	"time"
)

// oraclePreB6WatchSilent is the watch-silent rule of the insight verdict as the
// presenter's caller took it in Go before dbt owned the 36 h threshold
// (storage.watchSilent at 1e1f1f7e^): silent only when every reading of HRV and
// resting heart rate is older than 36 hours; unknown freshness is not silence.
func oraclePreB6WatchSilent(ctx context.Context, db *DB, now time.Time) bool {
	seen := db.MetricsLastSeenContext(ctx, "heart_rate_variability", "resting_heart_rate")
	if len(seen) == 0 {
		return false
	}
	for _, t := range seen {
		if now.Sub(t) <= 36*time.Hour {
			return false
		}
	}
	return true
}

// TestInsightWatchSilentMatchesPreB6Oracle pins the 36 h boundary of the
// watch_silent flag that insight_day verdicts use: the data_freshness_v1 macro
// must agree with the former Go rule at 35h59, 36h and just past it, for every
// combination of the two watch metrics.
func TestInsightWatchSilentMatchesPreB6Oracle(t *testing.T) {
	db, done := testDB(t)
	defer done()
	now := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	ages := []time.Duration{
		-1, // absent
		time.Hour, 35*time.Hour + 59*time.Minute, 36 * time.Hour, 36*time.Hour + time.Second, 36*time.Hour + time.Minute, 50 * time.Hour,
	}
	record := newTestRecord(t, db)
	silent := 0
	for _, hrv := range ages {
		for _, rhr := range ages {
			if _, err := db.pool.Exec(t.Context(), `DELETE FROM metric_points`); err != nil {
				t.Fatal(err)
			}
			for metric, age := range map[string]time.Duration{"heart_rate_variability": hrv, "resting_heart_rate": rhr} {
				if age >= 0 {
					insertTestPoint(t, db, record, metric, now.Add(-age).Format("2006-01-02 15:04:05 -0700"), "ok", 1)
				}
			}
			want := oraclePreB6WatchSilent(t.Context(), db, now)
			if got := db.watchSilent(t.Context(), now); got != want {
				t.Errorf("hrv %v rhr %v: watchSilent = %v, former Go rule %v", hrv, rhr, got, want)
			}
			if want {
				silent++
			}
		}
	}
	if silent == 0 || silent == len(ages)*len(ages) {
		t.Fatalf("the grid must cover both outcomes, silent in %d of %d", silent, len(ages)*len(ages))
	}
}
