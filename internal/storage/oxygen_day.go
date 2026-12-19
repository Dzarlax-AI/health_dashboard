package storage

import (
	"context"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/insight"
)

// oxygenDaySQL: $1 date, $2 the usual wake instant, used while the night of the
// date is unknown (NULL: then there is no daytime reading). The night ends where
// its main session ends, the window of the SpO2 tile itself. Stage intervals
// keep the readings of a nap or of the next night out of the daytime.
var oxygenDaySQL = nightMainSessionSQL(nightObservedPredicate, true, "$1", "$1") + `, oxygen_samples AS (
		SELECT source, qty, quality, ` + metricInstantSQL("date") + ` AS at
		  FROM metric_points
		 WHERE metric_name = 'blood_oxygen_saturation' AND substring(date,1,10) = $1
	), day_start AS (
		SELECT COALESCE((SELECT max(end_at) FROM main_session), $2::timestamptz AT TIME ZONE 'UTC') AS at
	), sleep_spans AS (
		SELECT ` + metricInstantSQL("date") + ` AS s_at,
		       ` + metricInstantSQL("date") + ` + (qty::text::numeric * 3600) * interval '1 second' AS e_at
		  FROM metric_points
		 WHERE metric_name IN ('sleep_deep','sleep_rem','sleep_core','sleep_unspecified')
		   AND substring(date,1,10) = $1
		   AND quality = 'ok' AND qty > 0 AND qty < 24
		   AND lower(units) IN ('h','hr','hrs','hour','hours')
		   AND NOT (COALESCE(origin,'live') <> 'apple_health_xml' AND substring(date,12,8) = '00:00:00')
	) SELECT * FROM (` + dbtmetrics.OxygenDaySQL + `) oxygen_day`

// OxygenDay reads the SpO2 of a date outside the night average: the newest
// awake reading and the repeated low readings. typicalWakeMin is minutes after
// local midnight, nil when unknown.
func (s *DB) OxygenDay(ctx context.Context, date string, typicalWakeMin *int) (insight.OxygenDay, error) {
	var out insight.OxygenDay
	loc := s.reportTZLocationContext(ctx)
	day, err := time.ParseInLocation(time.DateOnly, date, loc)
	if err != nil {
		return out, err
	}
	var wake *time.Time
	if typicalWakeMin != nil {
		w := time.Date(day.Year(), day.Month(), day.Day(), 0, *typicalWakeMin, 0, 0, loc).UTC()
		wake = &w
	}
	var at *time.Time
	if err := s.pool.QueryRow(ctx, oxygenDaySQL, date, wake).Scan(&out.Value, &at, &out.LowThreshold, &out.LowCount); err != nil {
		return insight.OxygenDay{}, err
	}
	if at != nil {
		// A wall time in UTC without a zone.
		out.At = time.Date(at.Year(), at.Month(), at.Day(), at.Hour(), at.Minute(), at.Second(), at.Nanosecond(), time.UTC).In(loc)
	}
	return out, nil
}
