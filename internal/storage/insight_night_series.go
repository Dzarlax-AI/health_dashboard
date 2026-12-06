package storage

import "context"

// NightMetricMean is the mean of one metric over the main-sleep window of one
// night, keyed by the wake date.
type NightMetricMean struct {
	WakeDate string
	Metric   string
	Mean     float64
	Samples  int
}

// Metrics that insight_day/1 reads over the main-sleep night window rather than
// as a daily mean (owner decision 2026-12-06): the same night as the sleep
// duration tile.
const (
	InsightNightRespiratoryRate = "respiratory_rate"
	InsightNightSpO2            = "blood_oxygen_saturation"
)

// nightWindowMetricMeansSQL averages ok-quality points inside the covered
// interval of each eligible completed night. The interval is the same window
// the sleep duration comes from. Points are not source-prioritised: each
// reading inside the night counts once. A night without a covered interval
// yields no row, so the receipt series simply has no item for that day.
const nightWindowMetricMeansSQL = `
	SELECT n.wake_date, p.metric_name, AVG(p.qty)::float8, COUNT(*)::int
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
	 GROUP BY n.wake_date, p.metric_name
	 ORDER BY n.wake_date, p.metric_name`

// NightWindowMetricMeans returns the overnight means of the requested metrics
// for eligible nights with wake dates in [fromWake, toWake].
func (s *DB) NightWindowMetricMeans(ctx context.Context, fromWake, toWake string, metrics ...string) ([]NightMetricMean, error) {
	rows, err := s.pool.Query(ctx, nightWindowMetricMeansSQL, fromWake, toWake, metrics)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NightMetricMean
	for rows.Next() {
		var m NightMetricMean
		if err := rows.Scan(&m.WakeDate, &m.Metric, &m.Mean, &m.Samples); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
