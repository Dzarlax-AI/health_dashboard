package storage

import (
	"context"
	"time"
)

// SleepNightSource is the canonical per-wake-date source pick of the sleep
// day series, plus that source's own stage sums for the date.
//
// Source is empty when no single source can be named: no sleep_total rows for
// the date in the chart-hours relation, or more than one source reported
// exactly the picked total (the pick value does not identify one device).
// Stage fields are nil when the picked source has no row for that metric, and
// are only populated when Source is set.
type SleepNightSource struct {
	Source                              string
	Deep, REM, Core, Unspecified, Awake *float64
}

// SleepNightSources returns, per wake date in [from, to], the source whose
// sleep_total the day series serves. It does not define a pick rule: the
// per-date value comes from sleepCrossValidationPickExpr, the same helper
// metricDataDayFromHourly uses for sleep_total on /api/metrics/data, and the
// source is the one whose per-source total equals that value. Reading goes
// through readChartHours, so it follows the same relation as the day readers.
// A date of grid_sleep_days has the device and stages of that row, like the day series.
// Days before the hourly cache starts are served from raw points by the day
// reader and are reported here with no source.
//
// from is YYYY-MM-DD and to is "YYYY-MM-DD 23:59:59", as for the day readers.
func (s *DB) SleepNightSources(ctx context.Context, from, to string) (map[string]SleepNightSource, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := readChartHours(ctx, s, "sleep_total", from, to, "day", func(unit *DB) (map[string]SleepNightSource, error) {
		hours := unit.chartHoursRelation()
		rows, err := unit.pool.Query(ctx, `
			WITH totals AS (
				SELECT SUBSTRING(hour,1,10) AS day, source, SUM(avg_val) AS source_total
				FROM `+hours+`
				WHERE metric_name = 'sleep_total' AND hour >= $1 AND hour <= $2
				GROUP BY SUBSTRING(hour,1,10), source
			), picked AS (
				SELECT day, `+sleepCrossValidationPickExpr("source_total")+` AS pick_total
				FROM totals GROUP BY day
			), winners AS (
				SELECT t.day, COUNT(*) AS n, MIN(t.source) AS source
				FROM totals t JOIN picked p ON p.day = t.day AND t.source_total = p.pick_total
				GROUP BY t.day
			)
			SELECT w.day, CASE WHEN w.n = 1 THEN w.source ELSE '' END, st.metric_name, st.v
			FROM winners w
			LEFT JOIN (
				SELECT SUBSTRING(hour,1,10) AS day, source, metric_name, SUM(avg_val) AS v
				FROM `+hours+`
				WHERE metric_name IN ('sleep_deep','sleep_rem','sleep_core','sleep_unspecified','sleep_awake')
				  AND hour >= $1 AND hour <= $2
				GROUP BY SUBSTRING(hour,1,10), source, metric_name
			) st ON w.n = 1 AND st.day = w.day AND st.source = w.source
			ORDER BY w.day`, from, to)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := map[string]SleepNightSource{}
		for rows.Next() {
			var day, source string
			var metric *string
			var v *float64
			if err := rows.Scan(&day, &source, &metric, &v); err != nil {
				return nil, err
			}
			n := out[day]
			n.Source = source
			if metric != nil && v != nil {
				switch *metric {
				case "sleep_deep":
					n.Deep = v
				case "sleep_rem":
					n.REM = v
				case "sleep_core":
					n.Core = v
				case "sleep_unspecified":
					n.Unspecified = v
				case "sleep_awake":
					n.Awake = v
				}
			}
			out[day] = n
		}
		return out, rows.Err()
	})
	if err != nil {
		return nil, err
	}
	days, err := s.sleepDays(ctx, from[:min(len(from), len(isoDate))], to[:min(len(to), len(isoDate))])
	if err != nil {
		return nil, err
	}
	for day, d := range days {
		out[day] = SleepNightSource{Source: d.Source, Deep: d.Deep, REM: d.REM, Core: d.Core, Unspecified: d.Unspecified, Awake: d.Awake}
	}
	return out, nil
}
