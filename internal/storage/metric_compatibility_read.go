package storage

import (
	"context"
	"slices"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"

	"github.com/jackc/pgx/v5"
)

// Keep explicit timestamps inclusive, and include every offset in a whole-day window.
func compatibilityDateWindow(to string) (filter, bound string) {
	op, bound := chartUpperBound(to)
	return "metric_name=ANY($1::text[]) AND date >= $2 AND date " + op + " $3", bound
}

func chartUpperBound(to string) (operator, bound string) {
	if date, wholeDay := strings.CutSuffix(to, " 23:59:59"); wholeDay {
		if day, err := time.Parse(time.DateOnly, date); err == nil {
			return "<", day.AddDate(0, 0, 1).Format(time.DateOnly)
		}
	}
	return "<=", to
}

const compatibilityHourly = `, compatible_hours AS (
	SELECT metric,SUBSTRING(date,1,13)||':00' AS hour,source,
	AVG(qty) AS qty,MIN(qty) AS low,MAX(qty) AS high,MIN(unit) AS unit
	FROM compatible WHERE qty>0 AND quality='ok'
	GROUP BY metric,SUBSTRING(date,1,13),source
) `

// Sum individual archive samples only within their own source/hour. A live
// reading wins an overlapping source/hour, but never suppresses another source.
var currentCompatibilityHourly = `, minute_values AS (
	SELECT metric, SUBSTRING(date,1,16) AS minute, SUBSTRING(date,21,5) AS utc_offset, source, grain,
	 CASE WHEN grain='legacy_live' AND metric IN (` + catalogSQLList(overlappingArchiveSampleMetrics) + `)
	      THEN MAX(qty) ELSE SUM(qty) END AS qty,
	 COUNT(*) AS point_count, MIN(qty) AS low, MAX(qty) AS high, MIN(unit) AS unit
	FROM compatible WHERE (qty>0 OR (grain='hour_sum' AND qty=0)) AND quality='ok'
	GROUP BY metric,SUBSTRING(date,1,16),SUBSTRING(date,21,5),source,grain
), hours_by_grain AS (
	SELECT metric, SUBSTRING(minute,1,13)||':00' AS hour, utc_offset, source, grain,
	 CASE WHEN grain IN ('archive_sample','hour_sum') OR metric IN (` + catalogSQLList(overlappingArchiveSampleMetrics) + `)
	      THEN SUM(qty) ELSE SUM(qty)/SUM(point_count) END AS qty,
	 MIN(low) AS low,MAX(high) AS high,MIN(unit) AS unit
	FROM minute_values GROUP BY metric,SUBSTRING(minute,1,13),utc_offset,source,grain
), compatible_hours AS (
	SELECT DISTINCT ON (metric,hour,utc_offset,source) metric,hour,utc_offset,source,qty,low,high,unit
	FROM hours_by_grain
	ORDER BY metric,hour,utc_offset,source,(grain='hour_sum') DESC,(grain='legacy_live') DESC
) `

func (s *DB) compatibleMetricData(metric, from, to, bucket, agg string, bySource bool) ([]SourceDataPoints, error) {
	filter, to := compatibilityDateWindow(to)
	query := metricCompatibilityCTE(filter, false)
	if metric == "step_count" {
		points := dbtmetrics.StepPointInputsSQL("metric_points", "health_records", filter)
		query = "WITH compatible AS (SELECT 'step_count'::text AS metric,date,source,qty,'count'::text AS unit,quality,grain FROM (" + points + ") inputs WHERE counted) "
	}
	source := "source"
	if !bySource {
		source = "''::text"
	}
	if bucket != "minute" && usesCurrentHourlyMetric(metric) {
		query += currentCompatibilityHourly
		period := "hour"
		if bucket == "day" {
			period = "SUBSTRING(hour,1,10)"
		}
		if bySource {
			query += `SELECT ` + period + ` AS bucket,source,SUM(qty),MIN(low),MAX(high)
				FROM compatible_hours GROUP BY bucket,source ORDER BY bucket,source`
		} else {
			// The day has one total (preferredSumSQL); inside an hour the largest wins.
			pick := "MAX(sum_val)"
			if bucket == "day" {
				pick = preferredSumSQL()
			}
			query += `SELECT bucket,''::text,` + pick + `,MIN(low),MAX(high) FROM (
				SELECT ` + period + ` AS bucket,source,SUM(qty) AS sum_val,MIN(low) AS low,MAX(high) AS high
				FROM compatible_hours GROUP BY bucket,source
			) totals GROUP BY bucket ORDER BY bucket`
		}
	} else if bucket == "hour" || bucket == "day" {
		period := "hour"
		if bucket == "day" {
			period = "SUBSTRING(hour,1,10)"
		}
		query += compatibilityHourly + `SELECT ` + period + ` AS bucket,` + source + ` AS src,AVG(qty),MIN(low),MAX(high)
		FROM compatible_hours GROUP BY bucket,src ORDER BY bucket,src`
	} else {
		if usesCurrentHourlyMetric(metric) {
			// Keep archive and live out of the same sample-time bucket.
			query += `, minute_samples AS (
				SELECT *, DENSE_RANK() OVER (
				 PARTITION BY metric,SUBSTRING(date,1,16),SUBSTRING(date,21,5),source
				 ORDER BY (grain='archive_sample') DESC, (grain='hour_sum') DESC
				) AS preferred
				FROM compatible WHERE qty>0 AND quality='ok'
			) `
			if !bySource && agg == "SUM" {
				query += `SELECT bucket,''::text,` + sumCombineExpr("source_sum") + `,MIN(low),MAX(high) FROM (
					SELECT ` + bucketExpression(bucket) + ` AS bucket,source,SUM(qty) AS source_sum,MIN(qty) AS low,MAX(qty) AS high
					FROM minute_samples WHERE preferred=1 GROUP BY bucket,source
				) totals GROUP BY bucket ORDER BY bucket`
			} else {
				query += `SELECT ` + bucketExpression(bucket) + ` AS bucket,` + source + ` AS src,` + agg + `(qty),MIN(qty),MAX(qty)
					FROM minute_samples WHERE preferred=1 GROUP BY bucket,src ORDER BY bucket,src`
			}
			return s.scanSourcePointsWithKey(query, metricNamesForRead(metric), from, to)
		}
		query += `SELECT ` + bucketExpression(bucket) + ` AS bucket,` + source + ` AS src,` + agg + `(qty),MIN(qty),MAX(qty)
		FROM compatible WHERE qty>0 GROUP BY bucket,src ORDER BY bucket,src`
	}
	return s.scanSourcePointsWithKey(query, metricNamesForRead(metric), from, to)
}

func compatibilityCatalogSQL() string {
	const filter = "metric_name=ANY($1::text[])"
	const distinctFilter = "metric_name=ANY(ARRAY(SELECT stored_key FROM catalog_keys WHERE exact_key)) AND source<>''"
	const rankedFilter = `metric_name=ANY(ARRAY(SELECT stored_key FROM catalog_keys WHERE NOT exact_key))
		OR (metric_name=ANY(ARRAY(SELECT stored_key FROM catalog_keys WHERE exact_key)) AND COALESCE(source,'')='')`
	// A single stored key with a non-empty source is unique at its exact date.
	// Only aliases, separate archive keys and coalesced sources can need rank.
	return "WITH " + compatibilityPercentReceipts("metric_points", filter) + `
	catalog_keys AS (
		SELECT stored_key,COUNT(*) OVER (PARTITION BY ` + canonicalMetricSQL("stored_key") + `)=1 AS exact_key
		FROM unnest($1::text[]) AS keys(stored_key)
	), catalog_rows AS (
		(
			WITH ` + metricCompatibilityUnitRows("metric_points", distinctFilter, compatibilityReceiptProof) + `
			SELECT metric,date,source,unit FROM compatible_units WHERE qty>0 AND quality='ok'
		)
		UNION ALL
		(
			WITH ` + metricCompatibilityProjection("metric_points", rankedFilter, compatibilityReceiptProof, false) + `
			SELECT metric,date,source,unit FROM compatible WHERE qty>0 AND quality='ok'
		)
	), source_hours AS (
		SELECT metric,SUBSTRING(date,1,13) AS hour,source,MIN(unit) AS min_unit,MAX(unit) AS max_unit
		FROM catalog_rows GROUP BY metric,hour,source
	)
	SELECT metric, CASE WHEN MIN(min_unit)=MAX(max_unit) THEN MIN(min_unit) ELSE '' END,
		COUNT(*),SUBSTRING(MIN(hour),1,10),SUBSTRING(MAX(hour),1,10)
	FROM source_hours GROUP BY metric`
}

func legacyCompatibilityCatalogSQL() string {
	const filter = "metric_name=ANY($1::text[])"
	return "WITH " + compatibilityPercentReceipts("metric_points", filter) +
		metricCompatibilityProjection("metric_points", filter, compatibilityReceiptProof, false) + `
		SELECT metric,CASE WHEN COUNT(DISTINCT unit)=1 THEN MIN(unit) ELSE '' END,
			COUNT(DISTINCT (SUBSTRING(date,1,13),source)),MIN(SUBSTRING(date,1,10)),MAX(SUBSTRING(date,1,10))
		FROM compatible WHERE qty>0 AND quality='ok' GROUP BY metric`
}

func (s *DB) queryCompatibleMetricSummaries(ctx context.Context, query string) ([]MetricSummary, error) {
	rows, err := s.pool.Query(ctx, query, compatibilityStoredMetricNames())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var values []MetricSummary
	for rows.Next() {
		var v MetricSummary
		if err = rows.Scan(&v.Name, &v.Units, &v.Count, &v.Min, &v.Max); err != nil {
			return nil, err
		}
		values = append(values, v)
	}
	return values, rows.Err()
}

func (s *DB) compatibleLatestMetricValues(ctx context.Context, legacy bool) ([]LatestValue, error) {
	hourly := compatibilityHourly
	keys := compatibilityStoredMetricNames()
	if !legacy {
		hourly = currentCompatibilityHourly
		keys = append(keys, currentHourlyStoredKeys...)
		// Combined steps, including a cached-only day, are emitted by the same
		// physical-hour projection used by the Activity chart.
		keys = slices.DeleteFunc(keys, func(key string) bool { return key == "step_count" || key == archiveSamplePrefix+"step_count" })
	}
	keys = slices.Compact(slices.Sorted(slices.Values(keys)))
	rows, err := s.pool.Query(ctx, compatibilityLatestSQL(hourly, legacy), keys, legacy, currentHourlyMetrics)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var values []LatestValue
	for rows.Next() {
		var v LatestValue
		if err = rows.Scan(&v.Metric, &v.Unit, &v.Date, &v.Value); err != nil {
			return nil, err
		}
		values = append(values, v)
	}
	return values, rows.Err()
}

// Find a candidate day per canonical metric using the stored keys' date
// indexes. Project the whole day so source totals and archive/live precedence
// stay identical. A rejected candidate falls back only for its own metric.
// The candidate selection and both projections share one MVCC snapshot.
func compatibilityLatestSQL(hourly string, legacy bool) string {
	aggregate := hourly + `,
    latest AS (SELECT metric,MAX(SUBSTRING(hour,1,10)) AS day FROM compatible_hours GROUP BY metric),
	by_source AS (
		SELECT h.metric,h.source,MIN(h.unit) AS unit,l.day,SUM(h.qty) AS sum_val,COUNT(*) AS hours
		FROM compatible_hours h JOIN latest l ON l.metric=h.metric AND SUBSTRING(h.hour,1,10)=l.day
		GROUP BY h.metric,h.source,l.day
	)
	SELECT metric,MIN(unit),day,
	 CASE WHEN NOT $2 AND metric=ANY($3::text[]) THEN ` + preferredSumSQL() + `
	      ELSE SUM(sum_val)/SUM(hours) END
	FROM by_source GROUP BY metric,day`
	return `WITH metric_keys AS (
		SELECT stored_key,` + canonicalMetricSQL("stored_key") + ` AS metric FROM unnest($1::text[]) AS k(stored_key)
	), candidate_days AS (
		SELECT k.metric,MAX(SUBSTRING(p.date,1,10)) AS day
		FROM metric_keys k
		CROSS JOIN LATERAL (
			SELECT date FROM metric_points
			WHERE metric_name=k.stored_key AND quality='ok'
			  AND (qty>0 OR (NOT $2 AND k.metric=ANY($3::text[]) AND qty=0))
			ORDER BY date DESC LIMIT 1
		) p
		GROUP BY k.metric
	), recent_points AS (
		SELECT p.* FROM metric_keys k JOIN candidate_days d USING(metric)
		CROSS JOIN LATERAL (
			SELECT * FROM metric_points
			WHERE metric_name=k.stored_key AND SUBSTRING(date,1,10)=d.day OFFSET 0
		) p
	), recent_results AS MATERIALIZED (
		WITH ` + metricCompatibilityProjection("recent_points", "true", compatibilityPointProof, legacy) + aggregate + `
	), remaining_keys AS MATERIALIZED (
		SELECT k.stored_key,d.day FROM metric_keys k JOIN candidate_days d USING(metric)
		WHERE NOT EXISTS (SELECT 1 FROM recent_results r WHERE r.metric=k.metric)
	), older_points AS MATERIALIZED (
		SELECT p.* FROM remaining_keys k
		CROSS JOIN LATERAL (
			SELECT * FROM metric_points
			WHERE metric_name=k.stored_key AND date<k.day OFFSET 0
		) p
	)
	SELECT * FROM recent_results
	UNION ALL
	SELECT * FROM (
		WITH ` + compatibilityPercentReceipts("older_points", "true") +
		metricCompatibilityProjection("older_points", "true", compatibilityReceiptProof, legacy) + aggregate + `
	) fallback`
}

// ListMetricsForContract includes the historical keys expected by legacy
// consumers, backed by the same stable unit projection as their graphs.
func (s *DB) ListMetricsForContract(legacy bool) ([]MetricSummary, error) {
	rows, err := s.ListMetrics()
	if err != nil {
		return nil, err
	}
	return metricCatalogForContract(rows, legacy), nil
}

func metricCatalogForContract(rows []MetricSummary, legacy bool) []MetricSummary {
	if !legacy {
		return rows
	}
	for _, row := range rows {
		for _, alias := range metricAliases {
			if row.Name == alias.canonical {
				legacyRow := row
				legacyRow.Name = alias.old
				rows = append(rows, legacyRow)
			}
		}
	}
	return rows
}

func (s *DB) LatestMetricsForContract(legacy bool) ([]LatestValue, error) {
	rows, err := s.latestMetricValues(legacy)
	if err != nil || !legacy {
		return rows, err
	}
	for _, row := range rows {
		for _, alias := range metricAliases {
			if row.Metric == alias.canonical {
				legacyRow := row
				legacyRow.Metric = alias.old
				rows = append(rows, legacyRow)
			}
		}
	}
	return rows, nil
}

// chartReadPool gives existing chart queries the caller's shared deadline
// without changing their autocommit fallback behavior.
type chartReadPool struct {
	storagePool
	ctx            context.Context
	publishedHours bool
}

func (p chartReadPool) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	return p.storagePool.Query(p.ctx, sql, args...)
}

func (p chartReadPool) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	return p.storagePool.QueryRow(p.ctx, sql, args...)
}

func (s *DB) chartReader(ctx context.Context) *DB {
	return &DB{pool: chartReadPool{storagePool: s.pool, ctx: ctx}, profileGraphSchema: s.profileGraphSchema}
}

func (s *DB) MetricDataForContract(metric, from, to, bucket, agg string, legacy bool) ([]DataPoint, error) {
	return s.MetricDataForContractContext(context.Background(), metric, from, to, bucket, agg, legacy)
}

func (s *DB) MetricDataForContractContext(ctx context.Context, metric, from, to, bucket, agg string, legacy bool) ([]DataPoint, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if metric == "step_count" && bucket == "day" && !legacy && agg == "SUM" && len(from) == len(time.DateOnly) {
		if end, wholeDay := strings.CutSuffix(to, " 23:59:59"); wholeDay {
			return s.stepObservationsWithDailyQuantities(ctx, from, end, to)
		}
	}
	points, err := readChartHours(ctx, s, metric, from, to, bucket, func(unit *DB) ([]DataPoint, error) {
		return unit.metricObservations(metric, from, to, bucket, agg, legacy)
	})
	// MIN and MAX ask for the extremum of the observations, not for the day.
	if err != nil || bucket != "day" || agg == "MIN" || agg == "MAX" {
		return points, err
	}
	return s.withSleepDays(ctx, metric, from, to, points)
}

func (s *DB) metricObservations(metric, from, to, bucket, agg string, legacy bool) ([]DataPoint, error) {
	if metric == "step_count" && (bucket == "hour" || bucket == "day") {
		return s.stepChart(from, to, bucket)
	}
	if !legacy && usesCurrentHourlyMetric(metric) {
		rows, err := s.compatibleMetricData(metric, from, to, bucket, "SUM", false)
		if len(rows) == 0 {
			return nil, err
		}
		return rows[0].Points, err
	}
	if !legacy || !usesMetricCompatibility(metric) {
		return s.GetMetricData(metric, from, to, bucket, agg)
	}
	rows, err := s.compatibleLegacyMetricData(metric, from, to, bucket, agg, false)
	if len(rows) == 0 {
		return nil, err
	}
	return rows[0].Points, err
}

func (s *DB) MetricDataBySourceForContractContext(ctx context.Context, metric, from, to, bucket, agg string, legacy bool) ([]SourceDataPoints, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return readChartHours(ctx, s, metric, from, to, bucket, func(unit *DB) ([]SourceDataPoints, error) {
		return unit.metricObservationsBySource(metric, from, to, bucket, agg, legacy)
	})
}

func (s *DB) MetricDataBySourceForContract(metric, from, to, bucket, agg string, legacy bool) ([]SourceDataPoints, error) {
	return s.MetricDataBySourceForContractContext(context.Background(), metric, from, to, bucket, agg, legacy)
}

func (s *DB) metricObservationsBySource(metric, from, to, bucket, agg string, legacy bool) ([]SourceDataPoints, error) {
	if metric == "step_count" && (bucket == "day" || bucket == "hour") {
		return s.stepChartBySource(from, to, bucket, legacy)
	}
	if !legacy && usesCurrentHourlyMetric(metric) {
		return s.compatibleMetricData(metric, from, to, bucket, "SUM", true)
	}
	if !legacy || !usesMetricCompatibility(metric) {
		return s.GetMetricDataBySource(metric, from, to, bucket, agg)
	}
	return s.compatibleLegacyMetricData(metric, from, to, bucket, agg, true)
}

func (s *DB) compatibleLegacyMetricData(metric, from, to, bucket, agg string, bySource bool) ([]SourceDataPoints, error) {
	if !bySource || (agg != "SUM" && agg != "MAX" && agg != "MIN") {
		agg = "AVG"
	}
	filter, to := compatibilityDateWindow(to)
	query := metricCompatibilityCTE(filter, true)
	source := "''::text"
	if bySource {
		source = "SUBSTRING(source,1,POSITION('|' IN source || '|')-1)"
	}
	if bucket == "minute" {
		sqlAgg := aggFuncFor(metric)
		if SumMetrics[CanonicalMetricName(metric)] && !bySource {
			query += `SELECT bucket,''::text,` + sumCombineExpr("source_sum") + `,MIN(low),MAX(high) FROM (
				SELECT SUBSTRING(date,1,16) AS bucket,source,SUM(qty) AS source_sum,MIN(qty) AS low,MAX(qty) AS high
				FROM compatible WHERE qty>0 GROUP BY bucket,source
			) totals GROUP BY bucket ORDER BY bucket`
		} else {
			query += `SELECT SUBSTRING(date,1,16) AS bucket,` + source + ` AS src,` + sqlAgg + `(qty),MIN(qty),MAX(qty)
				FROM compatible WHERE qty>0 GROUP BY bucket,src ORDER BY bucket,src`
		}
		return s.scanSourcePointsWithKey(query, metricNamesForRead(metric), from, to)
	}
	// The old reader weights observations directly outside the hourly cache
	// and weights each source/hour inside it. Preserve that boundary after
	// normalizing compatible units, including for old archive-only dates.
	query += compatibilityHourly + `, cached AS (
		SELECT hour, source FROM hourly_metrics WHERE metric_name=ANY($1::text[])
	), cache_limits AS (
		SELECT MIN(hour) AS first_hour, COUNT(*) FILTER (WHERE hour >= $2 AND hour <= $3) AS window_hours
		FROM cached
	), inputs AS (
		SELECT h.hour AS date,h.source,h.qty,h.low,h.high,true AS cached FROM compatible_hours h
		WHERE EXISTS (SELECT 1 FROM cached c WHERE c.hour=h.hour AND COALESCE(c.source,'')=h.source)
		UNION ALL
		SELECT date,source,qty,qty,qty,false FROM compatible, cache_limits
		WHERE qty>0 AND (first_hour IS NULL OR
		  ($4='day' AND NOT $5 AND SUBSTRING(date,1,10)<SUBSTRING(first_hour,1,10)) OR
		  (($4<>'day' OR $5) AND window_hours=0))
	) `
	period := "SUBSTRING(date,1,13)||':00'"
	if bucket == "day" {
		period = "SUBSTRING(date,1,10)"
	}
	query += `SELECT ` + period + ` AS bucket,` + source + ` AS src,
			CASE WHEN BOOL_OR(cached) THEN AVG(qty) ELSE ` + agg + `(qty) END,MIN(low),MAX(high)
		FROM inputs GROUP BY bucket,src ORDER BY bucket,src`
	return s.scanSourcePointsWithKey(query, metricNamesForRead(metric), from, to, bucket, bySource)
}

// Probe both ends of the date index for each stored name. Validate every
// competing row at the candidate timestamps before trusting either boundary.
// A bounded probe keeps a long run of rejected timestamps on the bulk path.
func compatibleDateRangeSQL(legacy bool) string {
	eligible := "(qty>0 OR (grain='hour_sum' AND qty=0)) AND quality='ok'"
	if legacy {
		eligible = "qty>0"
	}
	probe := func(order string) string {
		return "SELECT p.date FROM metric_points p WHERE p.metric_name=k.name ORDER BY p.date " + order + " LIMIT 32"
	}
	return `WITH keys AS (SELECT unnest($1::text[]) AS name),
	edges AS MATERIALIZED (
		SELECT k.name, dir, array_agg(p.date) AS dates FROM keys k
		CROSS JOIN LATERAL (
			SELECT 'lo' AS dir, lo.date FROM (` + probe("ASC") + `) lo
			UNION ALL SELECT 'hi', hi.date FROM (` + probe("DESC") + `) hi
		) p GROUP BY k.name,dir
	), candidate_dates AS (SELECT DISTINCT unnest(dates) AS date FROM edges),
	candidate_points AS MATERIALIZED (
		SELECT p.* FROM candidate_dates d CROSS JOIN keys k
		CROSS JOIN LATERAL (SELECT * FROM metric_points WHERE metric_name=k.name AND date=d.date OFFSET 0) p
	), accepted AS MATERIALIZED (
		WITH ` + metricCompatibilityProjection("candidate_points", "true", compatibilityPointProof, legacy) + `
		SELECT DISTINCT date FROM compatible WHERE ` + eligible + `
	), bounds AS (SELECT min(date) AS lo,max(date) AS hi FROM accepted),
	-- Unexamined rows of each key can only lie beyond its sampled edge.
	-- If the edge is exhausted all its dates have already been examined.
	proven AS (
		SELECT b.* FROM bounds b WHERE NOT EXISTS (
			SELECT FROM edges e WHERE cardinality(e.dates)=32 AND
			  (b.lo IS NULL OR CASE WHEN e.dir='lo' THEN b.lo > (SELECT max(x) FROM unnest(e.dates) x)
			                        ELSE b.hi < (SELECT min(x) FROM unnest(e.dates) x) END)
		)
	)
	SELECT substring(lo,1,10),substring(hi,1,10) FROM proven
	UNION ALL
	SELECT * FROM (
		` + metricCompatibilityCTE("metric_name=ANY($1::text[])", legacy) + `
		SELECT substring(min(date),1,10),substring(max(date),1,10) FROM compatible WHERE ` + eligible + `
		LIMIT (CASE WHEN EXISTS (SELECT FROM proven) THEN 0 ELSE 1 END)
	) fallback`
}
