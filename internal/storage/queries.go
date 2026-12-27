package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// MetricSummary is returned by ListMetrics.
type MetricSummary struct {
	Name       string
	Units      string
	UnitStatus string
	Count      int
	Min        string
	Max        string
}

const (
	MetricUnitKnown   = "known"
	MetricUnitUnknown = "unknown"
	MetricUnitMixed   = "mixed"
)

// DataPoint is a single time-bucketed value returned by metric data queries.
type DataPoint struct {
	Date string  `json:"date"`
	Qty  float64 `json:"qty"`
	Min  float64 `json:"min"`
	Max  float64 `json:"max"`
}

// SourceDataPoints groups DataPoints by device source.
type SourceDataPoints struct {
	Source string      `json:"source"`
	Points []DataPoint `json:"points"`
}

// CardData is a single metric card value for the dashboard.
type CardData struct {
	Metric string  `json:"metric"`
	Value  float64 `json:"value"`
	Prev   float64 `json:"prev"` // previous day value for trend indicator
	Unit   string  `json:"unit"`
	Date   string  `json:"date"`
}

// DashboardResponse is returned by GetDashboard.
type DashboardResponse struct {
	Date             string     `json:"date"`
	LastUpdated      string     `json:"last_updated"`
	CacheState       string     `json:"cache_state"`
	CacheCompletedAt string     `json:"cache_completed_at,omitempty"`
	Cards            []CardData `json:"cards"`
}

const (
	dashboardCacheStateComplete = "complete"
	dashboardCacheStateUpdating = "updating"
	// DashboardCacheStateUnavailable means no completed dashboard snapshot is
	// available yet. Callers that make durable decisions must defer rather than
	// treating it as an empty dashboard.
	DashboardCacheStateUnavailable = "unavailable"
)

// dashboardCacheQuery is run only by the background cache writer. Requests
// read dashboard_cache_snapshots instead, so they never observe this mutable
// intermediate state or fall back to metric_points.
//
// SUM and DAY metrics take the day value of the charts (preferredSumSQL, sleep
// cross-validation, daily_source_value); the other AVG metrics keep their
// raw-sample average through hourly sample counts.
var dashboardCacheQuery = `
	WITH latest AS (
		SELECT MAX(SUBSTRING(hour, 1, 10)) AS today
		FROM hourly_metrics
	), days AS (
		SELECT today,
		       (SELECT MAX(SUBSTRING(hour, 1, 10))
		        FROM hourly_metrics
		        WHERE SUBSTRING(hour, 1, 10) < latest.today) AS previous
		FROM latest
	), requested(metric, aggregation, ordinal) AS (
		VALUES
			('step_count', 'SUM', 1),
			('active_energy', 'SUM', 2),
			('basal_energy_burned', 'SUM', 3),
			('heart_rate', 'AVG', 4),
			('resting_heart_rate', 'DAY', 5),
			('heart_rate_variability', 'DAY', 6),
			('blood_oxygen_saturation', 'DAY', 7),
			('respiratory_rate', 'DAY', 8),
			('sleep_total', 'SUM', 9),
			('apple_exercise_time', 'SUM', 10),
			('walking_running_distance', 'SUM', 11),
			('wrist_temperature', 'AVG', 12)
	), carry_candidates AS (
		-- The latest earlier days with any non-zero hourly row. The card
		-- carries the newest of them whose source-resolved daily value is
		-- non-zero (see carried below), with its own date, when today has
		-- none. Bounded so the lookup stays on idx_hourly_metric_date.
		SELECT r.metric, c.date
		FROM requested r
		CROSS JOIN days d
		CROSS JOIN LATERAL (
			SELECT DISTINCT SUBSTRING(h.hour, 1, 10) AS date
			FROM hourly_metrics h
			WHERE h.metric_name = r.metric
			  AND SUBSTRING(h.hour, 1, 10) < d.today
			  AND h.avg_val <> 0
			ORDER BY 1 DESC
			LIMIT 31
		) c
	), wanted AS (
		SELECT r.metric, d.today AS date FROM requested r CROSS JOIN days d
		UNION
		SELECT r.metric, d.previous FROM requested r CROSS JOIN days d WHERE d.previous IS NOT NULL
		UNION
		SELECT metric, date FROM carry_candidates
	), source_totals AS (
		SELECT SUBSTRING(h.hour, 1, 10) AS date,
		       h.metric_name,
		       h.source,
		       SUM(h.avg_val)::double precision AS source_total
		FROM hourly_metrics h
		JOIN requested r ON r.metric = h.metric_name AND r.aggregation = 'SUM' AND r.metric <> 'step_count'
		JOIN wanted w ON w.metric = h.metric_name AND w.date = SUBSTRING(h.hour, 1, 10)
		GROUP BY SUBSTRING(h.hour, 1, 10), h.metric_name, h.source
	), sum_values AS (
		SELECT date,
		       metric_name,
		       CASE
		           WHEN metric_name LIKE 'sleep_%' THEN (` + sleepCrossValidationPickExpr("source_total") + `)
		           ELSE ` + preferredSumSQL() + `
		       END AS value
		FROM (SELECT date, metric_name, source, source_total, source_total AS sum_val FROM source_totals) source_totals
		GROUP BY date, metric_name
	), avg_values AS (
		SELECT SUBSTRING(h.hour, 1, 10) AS date,
		       h.metric_name,
		       (SUM(h.avg_val * h.sample_count) /
		        NULLIF(SUM(h.sample_count), 0))::double precision AS value
		FROM hourly_metrics h
		JOIN requested r ON r.metric = h.metric_name AND r.aggregation = 'AVG'
		JOIN wanted w ON w.metric = h.metric_name AND w.date = SUBSTRING(h.hour, 1, 10)
		GROUP BY SUBSTRING(h.hour, 1, 10), h.metric_name
	), day_sources AS (` + dbtmetrics.DailySourceRowsSQL("hourly_metrics", `(metric_name, SUBSTRING(hour, 1, 10)) IN (
		SELECT w.metric, w.date FROM wanted w JOIN requested r ON r.metric = w.metric AND r.aggregation = 'DAY')`) + `
	), day_values AS (
		SELECT date, metric_name, ` + dbtmetrics.DailySourceValueSQL("avg_val", dbtmetrics.DailySourceMeanSQL()) + `::double precision AS value
		FROM day_sources
		GROUP BY date, metric_name
	), step_days AS (` + physicalStepTotalsSQL("substring(date,1,10) in (select date from wanted where metric = 'step_count')", "hourly_metrics", "substring(hour,1,10) in (select date from wanted where metric = 'step_count')") + `
	), values_by_day AS (
		SELECT day AS date, 'step_count' AS metric_name, source_total AS value FROM step_days
		UNION ALL
		SELECT date, metric_name, value FROM sum_values
		UNION ALL
		SELECT date, metric_name, value FROM avg_values
		UNION ALL
		SELECT date, metric_name, value FROM day_values
	)
	SELECT d.today,
	       d.previous,
	       r.metric,
	       current.value,
	       COALESCE(previous.value, 0),
	       carried.date,
	       carried.value
	FROM days d
	CROSS JOIN requested r
	LEFT JOIN values_by_day current ON current.date = d.today AND current.metric_name = r.metric
	LEFT JOIN values_by_day previous ON previous.date = d.previous AND previous.metric_name = r.metric
	LEFT JOIN LATERAL (
		SELECT v.date, v.value
		FROM carry_candidates c
		JOIN values_by_day v ON v.date = c.date AND v.metric_name = c.metric
		WHERE c.metric = r.metric AND v.value <> 0
		ORDER BY v.date DESC
		LIMIT 1
	) carried ON true
	ORDER BY r.ordinal`

// LatestValue is the most recent value for a single metric, used by GetLatestMetricValues.
type LatestValue struct {
	Metric string  `json:"metric"`
	Value  float64 `json:"value"`
	Unit   string  `json:"unit"`
	Date   string  `json:"date"`
}

// GetLatestMetricValues returns the latest eligible value per metric. Steps use
// the same physical hours as the chart, including a measured zero.
func (s *DB) GetLatestMetricValues() ([]LatestValue, error) {
	return s.latestMetricValues(false)
}

func (s *DB) latestMetricValues(legacy bool) ([]LatestValue, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	sumList := make([]string, 0, len(SumMetrics))
	for m := range SumMetrics {
		sumList = append(sumList, "'"+m+"'")
	}
	sumIn := strings.Join(sumList, ",")
	var dailyAverages []string
	for _, spec := range dailyMetricSpecs {
		if !SumMetrics[spec.metric] {
			dailyAverages = append(dailyAverages, spec.metric)
		}
	}

	query := fmt.Sprintf(`
		WITH latest_day AS (
			SELECT metric_name, MAX(SUBSTRING(hour,1,10)) AS max_date
			FROM hourly_metrics
			GROUP BY metric_name
		),
		sum_agg AS (
			SELECT metric_name, max_date,
				CASE
					WHEN metric_name NOT LIKE 'sleep\_%%' ESCAPE '\' THEN %s
					WHEN SUM(CASE WHEN source LIKE '%%|%%' THEN 1 ELSE 0 END) > 0
					THEN SUM(CASE WHEN source LIKE '%%|%%' THEN sum_val ELSE 0 END)
					ELSE MAX(sum_val)
				END AS val
			FROM (
				SELECT h.metric_name, l.max_date, h.source, SUM(h.avg_val) AS sum_val
				FROM hourly_metrics h
				JOIN latest_day l ON h.metric_name = l.metric_name
					AND SUBSTRING(h.hour,1,10) = l.max_date
				WHERE h.metric_name IN (%s) AND h.metric_name <> 'step_count'
				GROUP BY h.metric_name, l.max_date, h.source
			) sub GROUP BY metric_name, max_date
		),
		avg_agg AS (
			SELECT h.metric_name, l.max_date, AVG(h.avg_val) AS val
			FROM hourly_metrics h
			JOIN latest_day l ON h.metric_name = l.metric_name
				AND SUBSTRING(h.hour,1,10) = l.max_date
			WHERE h.metric_name NOT IN (%s) AND h.metric_name <> ALL($1::text[])
			GROUP BY h.metric_name, l.max_date
		), latest_average_hours AS (
		    SELECT h.* FROM hourly_metrics h JOIN latest_day d ON d.metric_name=h.metric_name
		    AND substring(h.hour,1,10)=d.max_date WHERE h.metric_name=ANY($1::text[])
		),
		step_days AS (%s), per_source AS (%s)
		SELECT metric_name, '', date, %s FROM per_source GROUP BY metric_name,date
		UNION ALL
		SELECT metric_name, '', max_date, val FROM sum_agg
		UNION ALL
		SELECT metric_name, '', max_date, val FROM avg_agg
		UNION ALL
		SELECT 'step_count', 'count', day, source_total FROM step_days
		ORDER BY metric_name
	`, preferredSumSQL(), sumIn, sumIn, latestPhysicalStepsSQL(), dbtmetrics.DailySourceRowsSQL("latest_average_hours", "true"),
		dbtmetrics.DailySourceValueSQL("avg_val", dbtmetrics.DailySourceMeanSQL()))

	rows, err := s.pool.Query(ctx, query, dailyAverages)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LatestValue
	for rows.Next() {
		var v LatestValue
		if err := rows.Scan(&v.Metric, &v.Unit, &v.Date, &v.Value); err != nil {
			return nil, err
		}
		if usesSignedRawReads(v.Metric) {
			continue // cached rows hold only qty > 0; served from metric_points below
		}
		if v.Metric == "step_count" || (!usesMetricCompatibility(v.Metric) && (legacy || !usesCurrentHourlyMetric(v.Metric))) {
			out = append(out, v)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	compatible, err := s.compatibleLatestMetricValues(ctx, legacy)
	if err != nil {
		return nil, err
	}
	out = append(out, compatible...)
	signed, err := s.latestSignedMetricValues(ctx)
	if err != nil {
		return nil, err
	}
	out = append(out, signed...)
	kept := out[:0]
	for _, v := range out {
		if v.Date, v.Value, err = s.latestSleepDay(ctx, v.Metric, "9999-12-31", v.Date, v.Value); err != nil {
			return nil, err
		}
		if v.Date != "" {
			kept = append(kept, v)
		}
	}
	out = kept
	// A device that sends only stages has no point of the total.
	for _, c := range sleepDayColumns {
		if slices.ContainsFunc(out, func(v LatestValue) bool { return v.Metric == c.metric }) {
			continue
		}
		date, value, err := s.latestSleepDay(ctx, c.metric, "9999-12-31", "", 0)
		if err != nil {
			return nil, err
		}
		if date != "" {
			out = append(out, LatestValue{Metric: c.metric, Date: date, Value: value})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Metric < out[j].Metric })
	return out, nil
}

// MetricStats is returned by SummarizeMetric.
type MetricStats struct {
	Metric string      `json:"metric"`
	Units  string      `json:"units"`
	From   string      `json:"from"`
	To     string      `json:"to"`
	Count  int         `json:"count"`
	Avg    float64     `json:"avg"`
	Min    float64     `json:"min"`
	Max    float64     `json:"max"`
	Daily  []DataPoint `json:"daily"`
}

func (s *DB) ListMetrics() ([]MetricSummary, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	return s.listMetricsContext(ctx, compatibilityCatalogSQL())
}

const hourlyCatalogSQL = `
	SELECT metric_name, '', COUNT(*) AS cnt, MIN(SUBSTRING(hour,1,10)), MAX(SUBSTRING(hour,1,10))
	FROM hourly_metrics
	GROUP BY metric_name`

// metricUnitEvidenceQuery batches unit evidence over the complete raw history
// of the listed catalogue series, including the raw fallback used by
// historical charts. Aliases are grouped under their canonical series. No unit
// normalization or value conversion is performed; even equivalent spellings
// remain conservatively mixed.
func metricUnitEvidenceQuery() string {
	canonical := canonicalMetricSQL("p.metric_name")
	return `
	SELECT ` + canonical + ` AS metric,
	       COUNT(*) FILTER (WHERE NULLIF(BTRIM(p.units), '') IS NULL) AS missing,
	       COUNT(DISTINCT NULLIF(BTRIM(p.units), '')) AS distinct_units,
	       COALESCE(MIN(NULLIF(BTRIM(p.units), '')), '') AS unit
	FROM metric_points p
	WHERE ` + canonical + ` = ANY($1::text[])
	GROUP BY 1`
}

func (s *DB) listMetricsContext(ctx context.Context, compatibilitySQL string) ([]MetricSummary, error) {
	rows, err := s.pool.Query(ctx, hourlyCatalogSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []MetricSummary
	for rows.Next() {
		var m MetricSummary
		if err := rows.Scan(&m.Name, &m.Units, &m.Count, &m.Min, &m.Max); err != nil {
			return nil, err
		}
		if !usesMetricCompatibility(m.Name) && !usesSignedRawReads(m.Name) {
			out = append(out, m)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	compatible, err := s.queryCompatibleMetricSummaries(ctx, compatibilitySQL)
	if err != nil {
		return nil, err
	}
	out = append(out, compatible...)
	signed, err := s.signedMetricSummaries(ctx)
	if err != nil {
		return nil, err
	}
	out = append(out, signed...)
	if err := s.applyMetricUnitEvidence(ctx, out); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		// Preserve legacy precedence between the two projections on ties.
		if usesMetricCompatibility(out[i].Name) != usesMetricCompatibility(out[j].Name) {
			return !usesMetricCompatibility(out[i].Name)
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// applyMetricUnitEvidence sets a conservative unit and unit status for each
// catalogue series without changing counts, dates or chart values. A unit
// the compatibility projection already resolved is kept as known: its chart
// values are expressed in that unit. Otherwise a unit is claimed only when
// every raw sample carries the same non-empty unit.
func (s *DB) applyMetricUnitEvidence(ctx context.Context, metrics []MetricSummary) error {
	if len(metrics) == 0 {
		return nil
	}
	names := make([]string, len(metrics))
	for i := range metrics {
		names[i] = metrics[i].Name
	}
	rows, err := s.pool.Query(ctx, metricUnitEvidenceQuery(), names)
	if err != nil {
		return fmt.Errorf("read metric unit evidence: %w", err)
	}
	defer rows.Close()
	type evidence struct {
		missing, distinct int64
		unit              string
	}
	byName := make(map[string]evidence, len(metrics))
	for rows.Next() {
		var name string
		var e evidence
		if err := rows.Scan(&name, &e.missing, &e.distinct, &e.unit); err != nil {
			return fmt.Errorf("scan metric unit evidence: %w", err)
		}
		byName[name] = e
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate metric unit evidence: %w", err)
	}
	for i := range metrics {
		m := &metrics[i]
		if m.Units != "" {
			m.UnitStatus = MetricUnitKnown
			continue
		}
		e := byName[m.Name]
		switch {
		case e.distinct > 1:
			m.UnitStatus = MetricUnitMixed
		case e.distinct == 1 && e.missing == 0:
			m.Units, m.UnitStatus = e.unit, MetricUnitKnown
		default:
			m.UnitStatus = MetricUnitUnknown
		}
	}
	return nil
}

func (s *DB) GetMetricData(metric, from, to, bucket, aggFunc string) ([]DataPoint, error) {
	if aggFunc != "SUM" && aggFunc != "MAX" && aggFunc != "MIN" {
		aggFunc = "AVG"
	}

	if metric == "step_count" && (bucket == "hour" || bucket == "day") {
		return s.stepChart(from, to, bucket)
	}
	if usesSignedRawReads(metric) {
		return s.metricDataSigned(metric, from, to, bucket, aggFunc)
	}
	if usesMetricCompatibility(metric) {
		if bucket == "minute" {
			aggFunc = CurrentMetricAggregation(metric, aggFuncFor(metric))
		}
		result, err := s.compatibleMetricData(metric, from, to, bucket, aggFunc, false)
		if err != nil || len(result) == 0 {
			return nil, err
		}
		return result[0].Points, nil
	}

	switch bucket {
	case "minute":
		// Read directly from metric_points — minute_metrics is no longer populated.
		return s.metricDataRaw(metric, from, to, "minute", aggFuncFor(metric))
	case "hour":
		return s.metricDataFromCache(s.chartHoursRelation(), "hour", metric, from, to)
	case "day":
		return s.metricDataDayFromHourly(metric, from, to)
	}

	// Fallback: read directly from raw metric_points (should not be reached
	// in normal operation once the cache is populated).
	return s.metricDataRaw(metric, from, to, bucket, aggFunc)
}

// metricDataFromCache reads from a pre-aggregated table (minute_metrics or
// hourly_metrics), combining per-source rows using the metric's combine function.
func (s *DB) metricDataFromCache(table, col, metric, from, to string) ([]DataPoint, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	var combineVal string
	if SumMetrics[metric] {
		combineVal = sumCombineExpr("avg_val")
	} else {
		combineVal = "AVG(avg_val)"
	}
	query := fmt.Sprintf(`
		SELECT %s, %s, MIN(min_val), MAX(max_val)
		FROM %s
		WHERE metric_name = $1 AND %s >= $2 AND %s <= $3
		GROUP BY %s
		ORDER BY %s`, col, combineVal, table, col, col, col, col)

	rows, err := s.pool.Query(ctx, query, metric, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DataPoint
	for rows.Next() {
		var p DataPoint
		if err := rows.Scan(&p.Date, &p.Qty, &p.Min, &p.Max); err != nil {
			log.Printf("scan DataPoint: %v", err)
			continue
		}
		out = append(out, p)
	}

	// If cache is empty, fall back to raw data so the UI never returns nothing.
	if len(out) == 0 {
		bucket := "minute"
		if col == "hour" {
			bucket = "hour"
		}
		return s.metricDataRaw(metric, from, to, bucket, aggFuncFor(metric))
	}
	return out, rows.Err()
}

// metricDataDayFromHourly builds daily buckets by aggregating hourly_metrics.
// This is the third level of the cascade (hourly → daily).
// For any date range not covered by the hourly cache (e.g. historical Apple Health
// import data), it supplements with raw metric_points so the full history is visible.
func (s *DB) metricDataDayFromHourly(metric, from, to string) ([]DataPoint, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	// Find the earliest hour we have in the cache for this metric.
	hours := s.chartHoursRelation()
	var minHour *string
	if err := s.pool.QueryRow(ctx, `SELECT MIN(hour) FROM `+hours+` WHERE metric_name = $1`, metric).Scan(&minHour); err != nil {
		return nil, err
	}

	var out []DataPoint

	// Determine the first cached date (day granularity).
	cacheStartDate := ""
	if minHour != nil && len(*minHour) >= 10 {
		cacheStartDate = (*minHour)[:10]
	}

	fromDate := from
	if len(fromDate) > 10 {
		fromDate = fromDate[:10]
	}

	// If there is historical data before the cache starts, read it directly from metric_points.
	if cacheStartDate == "" || fromDate < cacheStartDate {
		rawTo := to
		if cacheStartDate != "" {
			// Stop one day before the first cached day to avoid overlap.
			rawTo = min(to, cacheStartDate)
		}
		rawPoints, rerr := s.metricDataRaw(metric, from, rawTo, "day", aggFuncFor(metric))
		if rerr != nil {
			return nil, rerr
		}
		out = append(out, rawPoints...)
	}

	if cacheStartDate == "" {
		// No cache at all — raw data already returned above.
		return out, nil
	}

	// Read cached (hourly_metrics) portion.
	hourlyFrom := from
	if minHour != nil && *minHour > from {
		hourlyFrom = *minHour
	}

	var query string
	if SumMetrics[metric] {
		var pickExpr string
		if isSleepMetric(metric) {
			pickExpr = sleepCrossValidationPickExpr("sum_val")
		} else {
			pickExpr = preferredSumSQL()
		}
		query = fmt.Sprintf(`
			SELECT day, %s, MIN(source_min), MAX(source_max)
			FROM (
				SELECT SUBSTRING(hour,1,10) AS day, source,
				       SUM(avg_val) AS sum_val, MIN(min_val) AS source_min, MAX(max_val) AS source_max
				FROM `+hours+`
				WHERE metric_name = $1 AND hour >= $2 AND hour <= $3
				GROUP BY SUBSTRING(hour,1,10), source
			) sub
			GROUP BY day
			ORDER BY day`, pickExpr)
	} else if isDailyAverageMetric(metric) {
		query = "WITH " + dailyAverageSeriesSQL(hours, "metric_name = $1 AND hour >= $2 AND hour <= $3")
	} else {
		query = `
			SELECT SUBSTRING(hour,1,10), AVG(avg_val), MIN(min_val), MAX(max_val)
			FROM ` + hours + `
			WHERE metric_name = $1 AND hour >= $2 AND hour <= $3
			GROUP BY SUBSTRING(hour,1,10)
			ORDER BY SUBSTRING(hour,1,10)`
	}

	rows, err := s.pool.Query(ctx, query, metric, hourlyFrom, to)
	if err != nil {
		return out, err
	}
	defer rows.Close()

	for rows.Next() {
		var p DataPoint
		if err := rows.Scan(&p.Date, &p.Qty, &p.Min, &p.Max); err != nil {
			log.Printf("scan DataPoint: %v", err)
			continue
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// dailyAverageSeriesSQL uses the same hourly and source weights as the daily cache
// writers for both the cached and raw portions of the metrics chart.
func dailyAverageSeriesSQL(hours, scope string) string {
	return "per_source AS (" + dbtmetrics.DailySourceRowsSQL(hours, scope) + ") " +
		"SELECT date, " + dbtmetrics.DailySourceValueSQL("avg_val", dbtmetrics.DailySourceMeanSQL()) + ", " +
		dbtmetrics.DailySourceValueSQL("min_val", "MIN(min_val)") + ", " + dbtmetrics.DailySourceValueSQL("max_val", "MAX(max_val)") + " FROM per_source GROUP BY date ORDER BY date"
}

// metricDataRaw reads directly from metric_points. Used as fallback when the
// pre-aggregated cache is empty, and for bucket=minute on short ranges before
// backfill runs.
func (s *DB) metricDataRaw(metric, from, to, bucket, aggFunc string) ([]DataPoint, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	upperOperator, to := chartUpperBound(to)
	bucketExpr := bucketExpression(bucket)
	if aggFunc != "SUM" && aggFunc != "MAX" && aggFunc != "MIN" {
		aggFunc = "AVG"
	}

	var query string
	if SumMetrics[metric] && bucket == "day" && !isSleepMetric(metric) && metric != "step_count" {
		query = `SELECT date, value, min, max FROM (` + rawDaySumsSQL("SELECT metric_name, date, source, qty, quality FROM "+
			legacyChartPointRelation(metric, upperOperator)+" WHERE metric_name = $1 AND date >= $2 AND date "+upperOperator+" $3") + `) days
			ORDER BY date`
	} else if SumMetrics[metric] {
		sleepDedup := sleepDedupClause(metric)
		var pickExpr string
		if isSleepMetric(metric) {
			pickExpr = sleepCrossValidationPickExpr("source_sum")
		} else {
			pickExpr = sumCombineExpr("source_sum")
		}
		query = fmt.Sprintf(`SELECT bucket, %s, MIN(source_min), MAX(source_max)
			FROM (
				SELECT %s AS bucket, source, SUM(qty) AS source_sum, MIN(qty) AS source_min, MAX(qty) AS source_max
				FROM %s
				WHERE metric_name = $1 AND date >= $2 AND date `+upperOperator+` $3 AND qty > 0 %s
				GROUP BY %s, source
			) sub
			GROUP BY bucket
			ORDER BY bucket`, pickExpr, bucketExpr, legacyChartPointRelation(metric, upperOperator), sleepDedup, bucketExpr)
	} else if isDailyAverageMetric(metric) && bucket == "day" && aggFunc == "AVG" {
		query = `WITH hourly_points AS (
            SELECT metric_name, date, source, qty, quality FROM metric_points
            WHERE metric_name = $1 AND date >= $2 AND date ` + upperOperator + ` $3
        ), hours AS (` + dbtmetrics.HourlyRowsSQL(false) + "), " + dailyAverageSeriesSQL("hours", "true")
	} else {
		query = "SELECT " + bucketExpr + " as bucket, " + aggFunc + `(qty), MIN(qty), MAX(qty)
			FROM metric_points
			WHERE metric_name = $1
			  AND date >= $2
			  AND date ` + upperOperator + ` $3
			  AND qty > 0
			GROUP BY ` + bucketExpr + `
			ORDER BY ` + bucketExpr
	}

	rows, err := s.pool.Query(ctx, query, metric, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DataPoint
	for rows.Next() {
		var p DataPoint
		if err := rows.Scan(&p.Date, &p.Qty, &p.Min, &p.Max); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *DB) GetMetricDataBySource(metric, from, to, bucket, aggFunc string) ([]SourceDataPoints, error) {
	if metric == "step_count" && (bucket == "day" || bucket == "hour") {
		return s.stepChartBySource(from, to, bucket, true)
	}
	if aggFunc != "SUM" && aggFunc != "MAX" && aggFunc != "MIN" {
		aggFunc = "AVG"
	}

	if usesSignedRawReads(metric) {
		return s.metricDataBySourceSigned(metric, from, to, bucket, aggFunc)
	}
	if usesMetricCompatibility(metric) {
		if bucket == "minute" {
			aggFunc = CurrentMetricAggregation(metric, aggFuncFor(metric))
		}
		return s.compatibleMetricData(metric, from, to, bucket, aggFunc, true)
	}

	pts, err := s.metricDataBySourceFromCache(metric, from, to, bucket)
	if err != nil || len(pts) == 0 {
		pts, err = s.metricDataBySourceRaw(metric, from, to, bucket, aggFunc)
	}
	return pts, err
}

func (s *DB) metricDataBySourceFromCache(metric, from, to, bucket string) ([]SourceDataPoints, error) {
	// minute_metrics is no longer populated; minute bucket falls through to raw.
	table, col := s.chartHoursRelation(), "hour"
	if bucket == "minute" {
		return s.metricDataBySourceRaw(metric, from, to, bucket, aggFuncFor(metric))
	}
	if bucket == "day" {
		// Aggregate hourly_metrics down to day per source.
		normSource := `SUBSTRING(source, 1, POSITION('|' IN source || '|') - 1)`
		agg := aggFuncFor(metric)
		query := fmt.Sprintf(`
			SELECT SUBSTRING(hour,1,10) as bkt, %s as src, %s(avg_val), MIN(min_val), MAX(max_val)
			FROM %s
			WHERE metric_name = $1 AND hour >= $2 AND hour <= $3
			GROUP BY SUBSTRING(hour,1,10), %s
			ORDER BY SUBSTRING(hour,1,10), %s`, normSource, agg, table, normSource, normSource)
		return s.scanSourcePoints(query, metric, from, to)
	}

	normSource := `SUBSTRING(source, 1, POSITION('|' IN source || '|') - 1)`
	agg := aggFuncFor(metric)
	query := fmt.Sprintf(`
		SELECT %s as bkt, %s as src, %s(avg_val), MIN(min_val), MAX(max_val)
		FROM %s
		WHERE metric_name = $1 AND %s >= $2 AND %s <= $3
		GROUP BY %s, %s
		ORDER BY %s, %s`, col, normSource, agg, table, col, col, col, normSource, col, normSource)
	return s.scanSourcePoints(query, metric, from, to)
}

func (s *DB) metricDataBySourceRaw(metric, from, to, bucket, aggFunc string) ([]SourceDataPoints, error) {
	upperOperator, to := chartUpperBound(to)
	bucketExpr := bucketExpression(bucket)
	normSource := `SUBSTRING(source, 1, POSITION('|' IN source || '|') - 1)`
	query := "SELECT " + bucketExpr + " as bucket, " + normSource + " as src, " + aggFunc + `(qty), MIN(qty), MAX(qty)
		FROM ` + legacyChartPointRelation(metric, upperOperator) + `
		WHERE metric_name = $1 AND date >= $2 AND date ` + upperOperator + ` $3 AND qty > 0
		` + sleepDedupClause(metric) + `
		GROUP BY ` + bucketExpr + `, ` + normSource + `
		ORDER BY ` + bucketExpr + `, ` + normSource
	return s.scanSourcePoints(query, metric, from, to)
}

func (s *DB) scanSourcePoints(query, metric, from, to string) ([]SourceDataPoints, error) {
	return s.scanSourcePointsWithKey(query, metric, from, to)
}

func (s *DB) scanSourcePointsWithKey(query string, key any, from, to string, extra ...any) ([]SourceDataPoints, error) {
	return s.scanSourcePointsArgs(query, append([]any{key, from, to}, extra...)...)
}

func (s *DB) scanSourcePointsArgs(query string, args ...any) ([]SourceDataPoints, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sourceMap := make(map[string][]DataPoint)
	var sourceOrder []string
	seen := make(map[string]bool)
	for rows.Next() {
		var bkt, src string
		var qty, mn, mx float64
		if err := rows.Scan(&bkt, &src, &qty, &mn, &mx); err != nil {
			return nil, err
		}
		if !seen[src] {
			seen[src] = true
			sourceOrder = append(sourceOrder, src)
		}
		sourceMap[src] = append(sourceMap[src], DataPoint{Date: bkt, Qty: qty, Min: mn, Max: mx})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var result []SourceDataPoints
	for _, src := range sourceOrder {
		result = append(result, SourceDataPoints{Source: src, Points: sourceMap[src]})
	}
	return result, nil
}

func (s *DB) GetDashboard() (*DashboardResponse, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	var payload []byte
	var completedAt time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT payload, completed_at
		FROM dashboard_cache_snapshots
		WHERE singleton = true`).Scan(&payload, &completedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			lastUpdated, err := s.dashboardLastUpdated(ctx)
			if err != nil {
				return nil, err
			}
			return &DashboardResponse{LastUpdated: lastUpdated, CacheState: DashboardCacheStateUnavailable}, nil
		}
		return nil, fmt.Errorf("read dashboard snapshot: %w", err)
	}

	var result DashboardResponse
	if err := json.Unmarshal(payload, &result); err != nil {
		return nil, fmt.Errorf("decode dashboard snapshot: %w", err)
	}
	lastUpdated, err := s.dashboardLastUpdated(ctx)
	if err != nil {
		return nil, err
	}
	result.LastUpdated = lastUpdated
	result.CacheCompletedAt = completedAt.UTC().Format(time.RFC3339Nano)
	if s.dashboardRefreshes.Load() > 0 {
		result.CacheState = dashboardCacheStateUpdating
	} else {
		result.CacheState = dashboardCacheStateComplete
	}
	return &result, nil
}

// dashboardLastUpdated preserves the documented receipt-time meaning of
// DashboardResponse.LastUpdated independently of the cache snapshot cadence.
//
// received_at is unindexed and every writer (InsertRaw, bulk and import-run
// inserts) takes the column default now(), i.e. its transaction start time.
// A transaction that validates before inserting (sleep rollout batches) can
// therefore get a later id with a slightly earlier received_at, so the newest
// ids are not strictly ordered by received_at. Taking MAX over a small window
// of the newest ids keeps the exact MAX(received_at) answer in practice while
// reading only the PK index instead of scanning health_records on every
// request. Any future writer that stores a historical received_at must not use
// this shortcut.
const dashboardLastUpdatedSQL = `SELECT MAX(received_at) FROM (
		SELECT received_at FROM health_records ORDER BY id DESC LIMIT 32) newest`

func (s *DB) dashboardLastUpdated(ctx context.Context) (string, error) {
	var lastUpdated *string
	if err := s.pool.QueryRow(ctx, dashboardLastUpdatedSQL).Scan(&lastUpdated); err != nil {
		return "", fmt.Errorf("read dashboard receipt timestamp: %w", err)
	}
	if lastUpdated == nil {
		return "", nil
	}
	return *lastUpdated, nil
}

// refreshDashboardSnapshot is used by integration tests and migration tooling.
// Production cache writers call the locked form immediately after all cache
// tables for their generation have been updated successfully.
func (s *DB) refreshDashboardSnapshot(ctx context.Context) error {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	return s.refreshDashboardSnapshotLocked(ctx)
}

func (s *DB) refreshDashboardSnapshotLocked(ctx context.Context) error {
	return s.withAggregatePublication(ctx, func(unit *DB) error {
		return unit.writeDashboardSnapshot(ctx)
	})
}

func (s *DB) writeDashboardSnapshot(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, dashboardCacheQuery)
	if err != nil {
		return fmt.Errorf("query dashboard cache: %w", err)
	}
	defer rows.Close()

	var result DashboardResponse
	var inputs []dashboardCardInput
	for rows.Next() {
		var today, previous *string
		var metric string
		var measured, carryValue *float64
		var previousValue float64
		var carryDate *string
		if err := rows.Scan(&today, &previous, &metric, &measured, &previousValue, &carryDate, &carryValue); err != nil {
			return fmt.Errorf("scan dashboard cache: %w", err)
		}
		if today == nil {
			break
		}
		result.Date = *today
		inputs = append(inputs, dashboardCardInput{
			Ord: len(inputs), Metric: metric, Today: *today, Previous: previous,
			Measured: measured, PreviousValue: previousValue,
			CarryDate: carryDate, CarryValue: carryValue,
		})
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate dashboard cache: %w", err)
	}
	// The snapshot may be built inside one maintenance transaction, where
	// every query shares a single connection and a second query cannot begin
	// until the first result set has been explicitly closed.
	rows.Close()
	if err := s.applySleepDayCards(ctx, inputs); err != nil {
		return err
	}
	// The carry-forward rule (a card without a value today shows its latest
	// earlier value with that day's date) is the dbt macro
	// dashboard_card_carry_v1.
	cards, err := s.carryDashboardCards(ctx, inputs)
	if err != nil {
		return err
	}
	result.Cards = cards
	if len(result.Cards) > 0 {
		units, err := s.dashboardSnapshotUnits(ctx, result.Cards)
		if err != nil {
			return err
		}
		for i := range result.Cards {
			result.Cards[i].Unit = units[result.Cards[i].Metric]
		}
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encode dashboard snapshot: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO dashboard_cache_snapshots (singleton, completed_at, payload)
		VALUES (true, NOW(), $1)
		ON CONFLICT (singleton) DO UPDATE
		SET completed_at = EXCLUDED.completed_at, payload = EXCLUDED.payload`, json.RawMessage(payload)); err != nil {
		return fmt.Errorf("write dashboard snapshot: %w", err)
	}
	return nil
}

// dashboardSnapshotUnits retains a unit only when the source data of the day
// a card's value belongs to (today, or the carried day) agrees on one
// non-empty value. A missing label is safer than claiming that miles are
// kilometres or kJ are kcal; this runs off-request-path while the completed
// snapshot is being built.
func (s *DB) dashboardSnapshotUnits(ctx context.Context, cards []CardData) (map[string]string, error) {
	metrics := make([]string, len(cards))
	dates := make([]string, len(cards))
	for i, c := range cards {
		metrics[i], dates[i] = c.Metric, c.Date
	}
	rows, err := s.pool.Query(ctx, `
		SELECT metric_name,
			CASE
				WHEN COUNT(*) FILTER (WHERE NULLIF(BTRIM(units), '') IS NULL) = 0
				 AND COUNT(DISTINCT NULLIF(BTRIM(units), '')) = 1
				THEN MIN(NULLIF(BTRIM(units), ''))
				ELSE ''
			END AS unit
		FROM metric_points
		JOIN unnest($1::text[], $2::text[]) AS card(metric, day)
		  ON card.metric = metric_name AND card.day = SUBSTRING(date, 1, 10)
		GROUP BY metric_name`, metrics, dates)
	if err != nil {
		return nil, fmt.Errorf("read dashboard units: %w", err)
	}
	defer rows.Close()
	units := make(map[string]string)
	for rows.Next() {
		var metric, unit string
		if err := rows.Scan(&metric, &unit); err != nil {
			return nil, fmt.Errorf("scan dashboard unit: %w", err)
		}
		units[metric] = unit
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dashboard units: %w", err)
	}
	return units, nil
}

func (s *DB) SummarizeMetric(metric string, days int) (*MetricStats, error) {
	if days <= 0 {
		days = 7
	}
	// Use latest date from data (not server time) to avoid timezone mismatch.
	_, maxDate, _ := s.GetMetricDateRange(metric)
	if maxDate == "" {
		return nil, fmt.Errorf("no data for %s", metric)
	}
	// A total of the running day does not count as one of the days: the window
	// then ends with yesterday, and today is listed beside it.
	today := s.UnfinishedDay(metric)
	lastDay := maxDate
	if today != "" && maxDate >= today {
		day, err := time.Parse("2006-01-02", today)
		if err != nil {
			return nil, fmt.Errorf("parse today %s: %w", today, err)
		}
		lastDay = day.AddDate(0, 0, -1).Format("2006-01-02")
	}
	to := maxDate + " 23:59:59"
	t, err := time.Parse("2006-01-02", lastDay)
	if err != nil {
		return nil, fmt.Errorf("parse max date %s: %w", lastDay, err)
	}
	from := t.AddDate(0, 0, -(days - 1)).Format("2006-01-02")

	// Get daily-level data (already handles SUM/AVG and per-source dedup).
	daily, err := s.MetricDataForContract(metric, from, to, "day", aggFuncFor(metric), false)
	if err != nil || len(daily) == 0 {
		return nil, fmt.Errorf("no data for %s in last %d days", metric, days)
	}

	// Compute stats from daily values (correct for both SUM and AVG metrics).
	finished, unfinished := SplitUnfinishedDay(daily, today)
	if len(finished) == 0 {
		return nil, fmt.Errorf("no finished day of %s in last %d days: today's total is still growing", metric, days)
	}
	stats := MetricStats{
		Metric: metric,
		From:   daily[0].Date,
		To:     daily[len(daily)-1].Date,
		Count:  len(finished),
		Min:    finished[0].Qty,
		Max:    finished[0].Qty,
		Daily:  daily,
	}
	sum := 0.0
	for _, p := range finished {
		sum += p.Qty
		if p.Qty < stats.Min {
			stats.Min = p.Qty
		}
		if p.Qty > stats.Max {
			stats.Max = p.Qty
		}
	}
	stats.Avg = sum / float64(len(finished))
	// A maximum already reached today stands.
	if unfinished != nil && unfinished.Qty > stats.Max {
		stats.Max = unfinished.Qty
	}

	if usesMetricCompatibility(metric) || usesCurrentHourlyMetric(metric) {
		stats.Units = CanonicalMetricUnit(metric)
		return &stats, nil
	}

	// Look up units from metric_points.
	unitsCtx, unitsCancel := queryCtx()
	defer unitsCancel()
	var units *string
	s.pool.QueryRow(unitsCtx, `SELECT units FROM metric_points WHERE metric_name = $1 AND units != '' LIMIT 1`, metric).Scan(&units)
	if units != nil {
		stats.Units = *units
	}

	return &stats, nil
}

// SleepNight is the sleep of one calendar day. Total is the whole day; Night (the main
// night) and Nap are set only where grid_sleep_days tells them.
type SleepNight struct {
	Date        string  `json:"date"`
	Total       float64 `json:"total"`
	Night       float64 `json:"night,omitempty"`
	Nap         float64 `json:"nap,omitempty"`
	Deep        float64 `json:"deep"`
	REM         float64 `json:"rem"`
	Core        float64 `json:"core"`
	Unspecified float64 `json:"unspecified,omitempty"`
	Awake       float64 `json:"awake"`
}

// GetSleepSummary returns the sleep of each calendar day of the date range: the row
// of grid_sleep_days (getLegacySleepSummary), or the active rollout publication.
func (s *DB) GetSleepSummary(from, to string) ([]SleepNight, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	return s.sleepSummaryContext(ctx, from, to)
}

func (s *DB) sleepSummaryContext(ctx context.Context, from, to string) ([]SleepNight, error) {
	var nights []SleepNight
	handled, err := s.withActiveSleepRollout(ctx, func(unit *DB, publication SleepRolloutPublication) error {
		var readErr error
		nights, readErr = unit.servedSleepSummary(ctx, publication, from, to)
		return readErr
	})
	if handled || err != nil {
		return nights, err
	}
	return s.getLegacySleepSummary(ctx, from, to)
}

// A date with a row of grid_sleep_days is that row and nothing else. Only a date
// without one (not computed yet) keeps the preferred-source pick over its points, as
// the day series does (withSleepDays).
func (s *DB) getLegacySleepSummary(ctx context.Context, from, to string) ([]SleepNight, error) {
	sleepDedup := sleepDedupClause("sleep_total")
	preferred := preferredSleepSourceSQL

	// Get all per-day, per-metric values using preferred source with cross-validation.
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT d, metric_name, (
			WITH source_totals AS (
				SELECT source, SUM(qty) AS source_total
				FROM metric_points
				WHERE metric_points.metric_name = sub.metric_name
				  AND SUBSTRING(metric_points.date,1,10) = sub.d
				  AND metric_points.qty > 0 %s
				GROUP BY source
			)
			%s
		) AS val
		FROM (
			SELECT DISTINCT SUBSTRING(date,1,10) AS d, metric_name
			FROM metric_points mp_outer
			WHERE mp_outer.metric_name IN ('sleep_total','sleep_deep','sleep_rem','sleep_core','sleep_unspecified','sleep_awake')
			  AND SUBSTRING(mp_outer.date,1,10) >= $1 AND SUBSTRING(mp_outer.date,1,10) <= $2 AND mp_outer.qty > 0
		) sub
		ORDER BY d`, sleepDedup, preferred),
		from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	nights := map[string]*SleepNight{}
	for rows.Next() {
		var d, metric string
		var val float64
		if err := rows.Scan(&d, &metric, &val); err != nil {
			return nil, err
		}
		n, ok := nights[d]
		if !ok {
			n = &SleepNight{Date: d}
			nights[d] = n
		}
		switch metric {
		case "sleep_total":
			n.Total = val
		case "sleep_deep":
			n.Deep = val
		case "sleep_rem":
			n.REM = val
		case "sleep_core":
			n.Core = val
		case "sleep_unspecified":
			n.Unspecified = val
		case "sleep_awake":
			n.Awake = val
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	days, err := s.sleepDays(ctx, from, to)
	if err != nil {
		return nil, err
	}
	for d, day := range days {
		nights[d] = &SleepNight{Date: d, Total: day.Total, Night: day.Night, Nap: day.Nap,
			Deep: zeroIfNil(day.Deep), REM: zeroIfNil(day.REM), Core: zeroIfNil(day.Core),
			Unspecified: zeroIfNil(day.Unspecified), Awake: zeroIfNil(day.Awake)}
	}

	// Sort by date.
	dates := make([]string, 0, len(nights))
	for d := range nights {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	out := make([]SleepNight, 0, len(dates))
	for _, d := range dates {
		out = append(out, *nights[d])
	}
	return out, nil
}

// QueryReadOnly executes an arbitrary SELECT and returns results as []map[string]any.
func (s *DB) QueryReadOnly(query string, args ...any) ([]map[string]any, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	q := strings.TrimSpace(strings.ToUpper(query))
	if !strings.HasPrefix(q, "SELECT") {
		return nil, fmt.Errorf("only SELECT queries are allowed")
	}
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	fields := rows.FieldDescriptions()
	cols := make([]string, len(fields))
	for i, fd := range fields {
		cols[i] = string(fd.Name)
	}

	var result []map[string]any
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(cols))
		for i, c := range cols {
			row[c] = vals[i]
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

// bucketExpression returns the SQL expression that truncates a date column
// to the requested time bucket.
func bucketExpression(bucket string) string {
	switch bucket {
	case "hour":
		return "SUBSTRING(date, 1, 13) || ':00'"
	case "day":
		return "SUBSTRING(date, 1, 10)"
	default: // minute
		return "SUBSTRING(date, 1, 16)"
	}
}

// GetMetricDateRange returns the earliest and latest dates for a metric.
// Returns empty strings (no error) when the metric has no data.
func (s *DB) GetMetricDateRange(metric string) (min, max string, err error) {
	return s.MetricDateRangeForContract(metric, false)
}

func (s *DB) MetricDateRangeForContract(metric string, legacy bool) (min, max string, err error) {
	ctx, cancel := queryCtx()
	defer cancel()

	var minN, maxN *string
	if usesMetricCompatibility(metric) || (!legacy && usesCurrentHourlyMetric(metric)) {
		err = s.pool.QueryRow(ctx, compatibleDateRangeSQL(legacy), metricNamesForRead(metric)).Scan(&minN, &maxN)
	} else {
		// The dates the chart shows a value for: rejected and empty readings are not in it.
		shown := " AND qty > 0 AND quality = 'ok'"
		switch {
		case usesSignedRawReads(metric):
			shown = " AND quality = 'ok'"
		case isSleepMetric(metric):
			shown = ""
		}
		err = s.pool.QueryRow(ctx,
			`SELECT SUBSTRING(MIN(date),1,10), SUBSTRING(MAX(date),1,10) FROM metric_points WHERE metric_name = $1`+shown,
			metric,
		).Scan(&minN, &maxN)
	}
	if err == nil {
		if minN != nil {
			min = *minN
		}
		if maxN != nil {
			max = *maxN
		}
	}
	return
}

// GetLatestMetricDate returns the latest date across all metric_points as a Unix timestamp.
// Returns 0 (no error) when the table is empty.
func (s *DB) GetLatestMetricDate() (int64, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	var ts *int64
	err := s.pool.QueryRow(ctx,
		`SELECT EXTRACT(EPOCH FROM MAX(date::TIMESTAMPTZ))::BIGINT FROM metric_points`,
	).Scan(&ts)
	if err != nil {
		return 0, err
	}
	if ts == nil {
		return 0, nil
	}
	return *ts, nil
}

const signedMetricFilter = `metric_name = $1 AND date >= $2 AND date %s $3 AND quality = 'ok'`

// metricDataSigned serves zero-or-signed keys (ordinals, valences) from
// metric_points without the qty > 0 filter the caches apply.
func (s *DB) metricDataSigned(metric, from, to, bucket, aggFunc string) ([]DataPoint, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	upperOperator, to := chartUpperBound(to)
	bucketExpr := bucketExpression(bucket)
	rows, err := s.pool.Query(ctx, "SELECT "+bucketExpr+" AS bucket, "+aggFunc+"(qty), MIN(qty), MAX(qty) FROM metric_points WHERE "+
		fmt.Sprintf(signedMetricFilter, upperOperator)+" GROUP BY "+bucketExpr+" ORDER BY "+bucketExpr, metric, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DataPoint
	for rows.Next() {
		var p DataPoint
		if err := rows.Scan(&p.Date, &p.Qty, &p.Min, &p.Max); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *DB) metricDataBySourceSigned(metric, from, to, bucket, aggFunc string) ([]SourceDataPoints, error) {
	upperOperator, to := chartUpperBound(to)
	bucketExpr := bucketExpression(bucket)
	normSource := `SUBSTRING(source, 1, POSITION('|' IN source || '|') - 1)`
	query := "SELECT " + bucketExpr + " AS bucket, " + normSource + " AS src, " + aggFunc + "(qty), MIN(qty), MAX(qty) FROM metric_points WHERE " +
		fmt.Sprintf(signedMetricFilter, upperOperator) + " GROUP BY " + bucketExpr + ", " + normSource + " ORDER BY " + bucketExpr + ", " + normSource
	return s.scanSourcePoints(query, metric, from, to)
}

// latestSignedMetricValues returns the mean of each zero-or-signed key on its
// latest day, read from metric_points.
func (s *DB) latestSignedMetricValues(ctx context.Context) ([]LatestValue, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.metric_name, MAX(p.units), l.day, AVG(p.qty)
		FROM metric_points p
		JOIN (SELECT metric_name, MAX(SUBSTRING(date,1,10)) AS day FROM metric_points
		      WHERE metric_name = ANY($1::text[]) AND quality = 'ok' GROUP BY metric_name) l
		  ON l.metric_name = p.metric_name AND SUBSTRING(p.date,1,10) = l.day
		WHERE p.quality = 'ok'
		GROUP BY p.metric_name, l.day`, dbtmetrics.HealthKitZeroOrSignedKeys())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LatestValue
	for rows.Next() {
		var v LatestValue
		if err := rows.Scan(&v.Metric, &v.Unit, &v.Date, &v.Value); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *DB) signedMetricSummaries(ctx context.Context) ([]MetricSummary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT metric_name, MAX(units), COUNT(*), MIN(SUBSTRING(date,1,10)), MAX(SUBSTRING(date,1,10))
		FROM metric_points WHERE metric_name = ANY($1::text[]) AND quality = 'ok' GROUP BY metric_name`,
		dbtmetrics.HealthKitZeroOrSignedKeys())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MetricSummary
	for rows.Next() {
		var m MetricSummary
		if err := rows.Scan(&m.Name, &m.Units, &m.Count, &m.Min, &m.Max); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
