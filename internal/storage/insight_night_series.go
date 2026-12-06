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

// nightWindowPointsSQL selects the ok-quality points inside the covered
// interval of each eligible completed night. The interval is the same window
// the sleep duration comes from. Points are not source-prioritised and not
// averaged: each reading inside the night is returned once. A night without a
// covered interval yields no point.
const nightWindowPointsSQL = `
	SELECT n.wake_date, p.metric_name, p.qty::float8
	  FROM completed_night_sleep n
	  JOIN metric_points p
	    ON p.metric_name = ANY($3::text[])
	   AND p.quality = 'ok'
	   AND SUBSTRING(p.date, 1, 10) BETWEEN (n.wake_date::date - 1)::text AND n.wake_date
	   AND CASE WHEN pg_input_is_valid(p.date, 'timestamp with time zone')
	            THEN p.date::timestamptz END BETWEEN n.covered_interval_start AND n.covered_interval_end
	 WHERE n.claim_eligibility = 'eligible'
	   AND n.covered_interval_start IS NOT NULL AND n.covered_interval_end IS NOT NULL
	   AND n.wake_date BETWEEN $1 AND $2
	 ORDER BY n.wake_date, p.metric_name, p.date, p.qty`

// NightWindowMetricPoints returns the raw points of the requested metrics for
// eligible nights with wake dates in [fromWake, toWake].
func (s *DB) NightWindowMetricPoints(ctx context.Context, fromWake, toWake string, metrics ...string) ([]NightMetricPoint, error) {
	rows, err := s.pool.Query(ctx, nightWindowPointsSQL, fromWake, toWake, metrics)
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
