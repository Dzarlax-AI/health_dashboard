package storage

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"health-receiver/internal/health"
)

// ErrNoHourlyMetricData is an expected empty-install state, not a transient
// failure. Coordinators use it to wait for new ingestion instead of polling
// the database forever.
var ErrNoHourlyMetricData = errors.New("no hourly metric data")

// RunIncrementalBackfill fills all pre-aggregated caches for data that is
// not yet cached. Safe to call from a goroutine at any time and returns the
// first failed stage so callers do not publish dependent stale state.
func (s *DB) RunIncrementalBackfill() error {
	if err := s.BackfillAggregates(false); err != nil {
		return fmt.Errorf("backfill aggregates: %w", err)
	}
	if err := s.BackfillScores(false); err != nil {
		return fmt.Errorf("backfill scores: %w", err)
	}
	return nil
}

// RunIncrementalBackfillForDates rebuilds caches for an explicit date set
// (YYYY-MM-DD) instead of the rolling "last 7 days" window. Used as the
// debounced safety net after POST /health bursts — the dates are exactly
// those reported by the iOS payloads, so nothing older silently slips
// through the cracks.
func (s *DB) RunIncrementalBackfillForDates(dates []string) {
	_ = s.RunIncrementalBackfillForDatesAt(dates, time.Now())
}

func (s *DB) RunIncrementalBackfillForDatesAt(dates []string, today time.Time) error {
	if len(dates) == 0 {
		return nil
	}
	if err := s.UpsertRecentCache(dates, true); err != nil {
		return err
	}
	return s.RunReadinessRedesignBackfillForDatesAt(dates, today)
}

// RecomputeReadinessSince re-runs the sliding-window readiness computation for
// every output day from `fromDate` (YYYY-MM-DD) to the latest day with data.
// Cheap when fromDate is recent; equivalent to a full BackfillScores when it
// reaches the start of recorded history.
//
// Called inline after UpsertRecentCache so per-POST data appears with a fresh
// readiness score without waiting for a scheduled job.
func (s *DB) RecomputeReadinessSince(fromDate string) error {
	ctx, cancel := queryCtx()
	defer cancel()
	var latest *string
	if err := s.pool.QueryRow(ctx,
		`SELECT MAX(SUBSTRING(hour,1,10)) FROM hourly_metrics`).Scan(&latest); err != nil || latest == nil {
		if err != nil {
			return err
		}
		return ErrNoHourlyMetricData
	}
	tFrom, err := time.Parse("2006-01-02", fromDate)
	if err != nil {
		log.Printf("recompute readiness: parse fromDate %q: %v", fromDate, err)
		return err
	}
	tLatest, err := time.Parse("2006-01-02", *latest)
	if err != nil {
		log.Printf("recompute readiness: parse latest %q: %v", *latest, err)
		return err
	}
	days := int(tLatest.Sub(tFrom).Hours()/24) + 1
	if days <= 0 {
		days = 1
	}
	pts, err := s.computeReadinessHistory(days)
	if err != nil {
		log.Printf("recompute readiness from %s: %v", fromDate, err)
		return err
	}
	// History omits dates without an eligible night. Clear withdrawn scores
	// in the same transaction, with the maintenance writer's input recheck.
	scored := make(map[string]bool, len(pts))
	for _, p := range pts {
		scored[p.Date] = true
	}
	var gaps []string
	for i := 0; i < days; i++ {
		date := tFrom.AddDate(0, 0, i).Format(time.DateOnly)
		if !scored[date] {
			gaps = append(gaps, date)
		}
	}
	if err := s.saveReadinessWindow(pts, gaps); err != nil {
		return fmt.Errorf("save readiness scores: %w", err)
	}
	log.Printf("recomputed readiness for %d days (from %s)", len(pts), fromDate)
	return nil
}

// ScoreVersion identifies the readiness formula revision.
// Bump this constant whenever the scoring logic changes —
// rows with an older version will be ignored by the cache
// and recomputed on the next request or backfill run.
//
// 5: readiness on night-window heart rate and HRV (docs/ai-plans/2026-12-08-readiness-v5-night-window.md).
// 6: formula 5 with the HRV z on the natural-log scale (science audit stand 4.E).
// 7: formula 6 with the 1 bpm heart-rate spread floor of the shared night baseline (readiness and the monitor
// get the same z), baseline freshness (>= 3 baseline nights dated D-20..D-7, else the channel is absent as
// "stale_baseline"), value > 0 on both night channels, and headline_v3 (science audit stage 5).
// 8: formula 7 without the long-sleep penalty (science audit stage 7, sleep #11, hrv P10) and with today's night
// counted once in the sleep z (trend term = six previous nights, sleep #14).
// 9: the arithmetic of formula 8 on other inputs: heart rate, HRV and sleep of a night come from the leading
// device, or from another one when it has no value, and are compared with the nights of that same device only;
// sleep is the time asleep by the device's stages, the total it sent when there are none
// (docs/ai-plans/2026-12-22-lead-device-and-norms.md, stage 3).
const ScoreVersion = 9

// HasStaleScores returns true if daily_scores contains rows with an outdated
// score_version. This means the scoring formula changed since the last backfill
// and a force rebuild is needed to recompute all readiness scores.
func (s *DB) HasStaleScores() bool {
	ctx, cancel := queryCtx()
	defer cancel()
	var exists bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM daily_scores WHERE score_version IS NOT NULL AND score_version != $1 LIMIT 1)`,
		ScoreVersion,
	).Scan(&exists); err != nil {
		log.Printf("HasStaleScores: %v", err)
		return false
	}
	return exists
}

// readinessFromCache returns the most-recent `limit` readiness scores
// (ascending by date) that match the current ScoreVersion.
func (s *DB) readinessFromCache(limit int) ([]health.ReadinessPoint, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.readinessFromCacheThrough(ctx, limit, "")
}

func (s *DB) readinessFromCacheThrough(ctx context.Context, limit int, through string) ([]health.ReadinessPoint, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT date, readiness FROM daily_scores
		WHERE score_version = $1 AND ($3::text='' OR date <= $3)
        ORDER BY date DESC
        LIMIT $2`, ScoreVersion, limit, through)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var pts []health.ReadinessPoint
	for rows.Next() {
		var p health.ReadinessPoint
		var score *int
		if err := rows.Scan(&p.Date, &score); err != nil {
			log.Printf("readinessFromCache scan: %v", err)
			continue
		}
		// A scored-version row with a NULL readiness is a date without a score.
		if score == nil {
			p.NoScore = true
		} else {
			p.Score = *score
		}
		pts = append(pts, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("readinessFromCache iterate: %w", err)
	}
	// reverse to ascending order
	for i, j := 0, len(pts)-1; i < j; i, j = i+1, j-1 {
		pts[i], pts[j] = pts[j], pts[i]
	}
	return pts, nil
}

// saveReadinessScores upserts readiness scores without touching metric columns.
func (s *DB) saveReadinessScores(pts []health.ReadinessPoint) error {
	return s.saveReadinessWindow(pts, nil)
}

func (s *DB) saveReadinessWindow(pts []health.ReadinessPoint, gaps []string) error {
	ctx, cancel := longCtx()
	defer cancel()

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	now := time.Now().Format(time.RFC3339)
	for _, p := range pts {
		if _, err := tx.Exec(ctx, `
			INSERT INTO daily_scores (date, readiness, score_version, computed_at)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT(date) DO UPDATE SET
				readiness     = excluded.readiness,
				score_version = excluded.score_version,
				computed_at   = excluded.computed_at`,
			p.Date, readinessColumn(p), ScoreVersion, now,
		); err != nil {
			return fmt.Errorf("save %s: %w", p.Date, err)
		}
	}
	if len(gaps) > 0 {
		if _, err := tx.Exec(ctx, clearWithdrawnReadinessSQL(readinessNightWindowDisabled), gaps, ScoreVersion); err != nil {
			return fmt.Errorf("clear withdrawn readiness: %w", err)
		}
	}
	if err := s.commitBriefingWrite(ctx, tx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// isCacheRecent returns true when the cache has at least one entry and the
// most-recent date is within the last two days (accounts for late phone syncs).
func (s *DB) isCacheRecent(pts []health.ReadinessPoint) bool {
	if len(pts) == 0 {
		return false
	}
	thresholdTime, _ := time.Parse("2006-01-02", s.Today())
	threshold := thresholdTime.AddDate(0, 0, -2).Format("2006-01-02")
	return pts[len(pts)-1].Date >= threshold
}

// InvalidateRecentScores NULLs out the readiness columns for the last `days`
// days so they are recomputed on the next GetReadinessHistory call.
// Metric columns (hrv_avg, steps, …) are preserved.
// Safe to call from a goroutine; errors are logged, not returned.
func (s *DB) InvalidateRecentScores(days int) {
	today, _ := time.Parse("2006-01-02", s.Today())
	cutoff := today.AddDate(0, 0, -days).Format("2006-01-02")
	ctx, cancel := queryCtx()
	defer cancel()
	if _, err := s.execBriefingWrite(ctx,
		`UPDATE daily_scores SET readiness=NULL, score_version=NULL WHERE date >= $1`, cutoff,
	); err != nil {
		log.Printf("invalidate recent scores: %v", err)
	}
}

// BackfillScores (re)computes readiness scores for all dates that have health
// data.  If force=true the entire cache is cleared first; otherwise only rows
// with an outdated score_version are removed before computing.
//
// It holds cacheMu like every other cache writer (ingest, aggregate backfill):
// without it a long score backfill could overwrite readiness/metric values the
// ingest path had just refreshed.
func (s *DB) BackfillScores(force bool) error {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	ctx, cancel := longCtx()
	defer cancel()
	if force {
		// Clear readiness columns and rebuild metric columns too
		// (ensures consistency when scoring or aggregation logic changes).
		if _, err := s.execBriefingWrite(ctx, `UPDATE daily_scores SET readiness=NULL, score_version=NULL`); err != nil {
			return fmt.Errorf("clear readiness cache: %w", err)
		}
		if err := s.BuildDailyMetrics(true); err != nil {
			return fmt.Errorf("rebuild daily metrics during force score backfill: %w", err)
		}
		log.Println("daily_scores fully rebuilt (readiness + metrics)")
	} else {
		// NULL out stale-version rows so they get recomputed.
		if _, err := s.execBriefingWrite(ctx,
			`UPDATE daily_scores SET readiness=NULL, score_version=NULL WHERE score_version != $1`,
			ScoreVersion,
		); err != nil {
			return fmt.Errorf("remove stale scores: %w", err)
		}
	}

	var earliest, latest *string
	if err := s.pool.QueryRow(ctx,
		`SELECT MIN(SUBSTRING(hour,1,10)), MAX(SUBSTRING(hour,1,10)) FROM hourly_metrics`,
	).Scan(&earliest, &latest); err != nil || earliest == nil {
		return fmt.Errorf("no metric data found")
	}

	tEarliest, err := time.Parse("2006-01-02", *earliest)
	if err != nil {
		return fmt.Errorf("parse earliest date: %w", err)
	}
	tLatest, err := time.Parse("2006-01-02", *latest)
	if err != nil {
		return fmt.Errorf("parse latest date: %w", err)
	}
	days := int(tLatest.Sub(tEarliest).Hours()/24) + 2

	log.Printf("backfilling readiness scores for ~%d days (from %s)…", days, *earliest)

	pts, err := s.computeReadinessHistory(days)
	if err != nil {
		return fmt.Errorf("compute: %w", err)
	}

	if err := s.saveReadinessScores(pts); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	log.Printf("saved %d readiness scores (ScoreVersion=%d)", len(pts), ScoreVersion)
	return nil
}

// readinessColumn is the daily_scores.readiness value of a point: NULL for a
// date without a score, never 0 or a neutral 70.
func readinessColumn(p health.ReadinessPoint) any {
	if p.NoScore {
		return nil
	}
	return p.Score
}
