package storage

import "context"

// NightMetricPoint is one raw ok-quality reading inside the main-sleep window
// of one night, keyed by the wake date. Go only snapshots the points into the
// insight_day receipt (night_points); the overnight mean is calculated by dbt
// (insight_night_vitals_v1).
type NightMetricPoint struct {
	WakeDate string
	Metric   string
	Value    float64
}

// Metrics that insight_day/1 reads over the main-sleep night window rather than
// as a daily mean (owner decision 2026-12-06): the same night as the sleep
// duration tile.
const (
	InsightNightRespiratoryRate = "respiratory_rate"
	InsightNightSpO2            = "blood_oxygen_saturation"
)

// nightWindowPointsSQL selects the ok-quality points inside the main-sleep
// episode of each eligible completed night. The window is the selected
// episode's own half-open interval [start_at, end_at) from
// completed_sleep_episode, not the night's covered_interval, which is the
// tenant-local noon-to-noon coverage window and would let daytime readings in.
// The main episode is the longest complete episode of the night's source and
// source epoch (an episode left from another epoch is stale) (ties
// to the earliest start); a night without one yields no point. The point
// instant is the indexed UTC wall time of idx_points_metric_instant, so the
// comparison is authoritative whatever offset the date text was written with.
// Points are not source-prioritised and not averaged: each reading inside the
// night is returned once. A UTC ("+0000") rendering and a local-offset
// rendering of one observation (same metric, source, units, quantity and UTC
// instant) are one reading, as in aggregate contract 6: the nonzero-offset
// rendering, then the bytewise-first date, is the one counted. A distinct
// quantity, unit or source at the same instant stays distinct. NULL quantities
// are skipped.
var nightWindowPointsSQL = nightWindowPointsSQLWith(`n.claim_eligibility = 'eligible'`)

// nightWindowObservedPointsSQL is the same window for a morning snapshot taken
// before the night is finalized (claim eligibility stays 'ineligible' until
// 18:00): complete, plausible nights are accepted whatever their finalization
// state; partial and implausible nights stay out.
var nightWindowObservedPointsSQL = nightWindowPointsSQLWith(`n.capture_completeness = 'complete' AND n.duration_assessment = 'plausible'`)

func nightWindowPointsSQLWith(nightPredicate string) string {
	return `
	WITH main_episode AS (
		SELECT DISTINCT ON (n.wake_date) n.wake_date, e.start_at, e.end_at
		  FROM completed_night_sleep n
		  JOIN completed_sleep_episode e
		    ON e.wake_date = n.wake_date AND e.source = n.source AND e.source_epoch = n.source_epoch
		   AND e.capture_state = 'complete'
		 WHERE ` + nightPredicate + `
		   AND n.wake_date BETWEEN $1 AND $2
		   AND e.end_at > e.start_at
		 ORDER BY n.wake_date, e.end_at - e.start_at DESC, e.start_at, e.episode_id
	)
	SELECT d.wake_date, d.metric_name, d.qty
	  FROM (
		SELECT DISTINCT ON (m.wake_date, p.metric_name, COALESCE(p.source,''), p.units, p.qty, ` + metricInstantSQL("p.date") + `)
		       m.wake_date, p.metric_name, p.date, p.qty::float8 AS qty
		  FROM main_episode m
		  JOIN metric_points p
		    ON p.metric_name = ANY($3::text[])
		   AND ` + metricInstantSQL("p.date") + ` >= (m.start_at AT TIME ZONE 'UTC')
		   AND ` + metricInstantSQL("p.date") + ` <  (m.end_at AT TIME ZONE 'UTC')
		 WHERE p.quality = 'ok' AND p.qty IS NOT NULL
		 ORDER BY m.wake_date, p.metric_name, COALESCE(p.source,''), p.units, p.qty, ` + metricInstantSQL("p.date") + `,
		          substring(p.date,22,4) = '0000', p.date COLLATE "C"
	  ) d
	 ORDER BY d.wake_date, d.metric_name, ` + metricInstantSQL("d.date") + `, d.qty`
}

// NightWindowMetricPoints returns the raw points of the requested metrics for
// eligible nights with wake dates in [fromWake, toWake], in time order within a
// night.
func (s *DB) NightWindowMetricPoints(ctx context.Context, fromWake, toWake string, metrics ...string) ([]NightMetricPoint, error) {
	return s.nightWindowMetricPoints(ctx, nightWindowPointsSQL, fromWake, toWake, metrics)
}

// NightWindowObservedMetricPoints is NightWindowMetricPoints for a snapshot of
// a night that may not be finalized yet (see nightWindowObservedPointsSQL).
func (s *DB) NightWindowObservedMetricPoints(ctx context.Context, fromWake, toWake string, metrics ...string) ([]NightMetricPoint, error) {
	return s.nightWindowMetricPoints(ctx, nightWindowObservedPointsSQL, fromWake, toWake, metrics)
}

func (s *DB) nightWindowMetricPoints(ctx context.Context, query, fromWake, toWake string, metrics []string) ([]NightMetricPoint, error) {
	rows, err := s.pool.Query(ctx, query, fromWake, toWake, metrics)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NightMetricPoint
	for rows.Next() {
		var m NightMetricPoint
		if err := rows.Scan(&m.WakeDate, &m.Metric, &m.Value); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
