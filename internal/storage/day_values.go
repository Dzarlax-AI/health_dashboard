package storage

import (
	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// One value of a metric per day. The fragments below are what the hourly and
// daily caches compute, over raw points, so a reader that cannot wait for the
// cache gets the same number. points selects metric_name, date, source, qty and
// quality from the raw points it is interested in.

// preferredSumSQL is the day total over per-source rows (source, sum_val): a
// watch, else a phone, else the largest.
func preferredSumSQL() string {
	return dbtmetrics.DailyPreferredSumSQL(sourcePriorityCondition("source", sumSourcePriority[0]), sourcePriorityCondition("source", sumSourcePriority[1]))
}

// daySourcesCTE is the per-source rows of every day and metric of points.
func daySourcesCTE(points string, sum bool) string {
	return "WITH hourly_points AS (" + points + "), hours AS (" + dbtmetrics.HourlyRowsSQL(sum) + "), per_source AS (" +
		dbtmetrics.DailySourceRowsSQL("hours", "true") + ")"
}

// rawDayValuesSQL returns (date, metric_name, value, n) for metrics that are
// averaged over a day; n counts the points of the day.
func rawDayValuesSQL(points string) string {
	return daySourcesCTE(points, false) + `, samples AS (
		SELECT substring(hour,1,10) AS date, metric_name, sum(sample_count)::int AS n FROM hours GROUP BY 1, 2
	), day_values AS (
		SELECT date, metric_name, ` + dbtmetrics.DailySourceValueSQL("avg_val", dbtmetrics.DailySourceMeanSQL()) + `::float8 AS value
		FROM per_source GROUP BY date, metric_name
	)
	SELECT date, metric_name, value, n FROM day_values JOIN samples USING (date, metric_name)`
}

// rawDaySumsSQL returns (date, metric_name, total, min, max) for metrics that
// are summed over a day. Sleep has its own rules and does not use it.
func rawDaySumsSQL(points string) string {
	return daySourcesCTE(points, true) + `
	SELECT date, metric_name, (` + preferredSumSQL() + `)::float8 AS value, min(min_val)::float8, max(max_val)::float8
	FROM per_source GROUP BY date, metric_name`
}

// rawDayPoints selects the points of metric $1 on the dates of the predicate.
func rawDayPoints(dates string) string {
	return "SELECT metric_name, date, source, qty, quality FROM metric_points WHERE metric_name = $1 AND " + dates
}
