package storage

import (
	"context"
	"fmt"
	"strings"
)

// maintenanceAggregatesRange selects the set-based aggregate unit. Tests switch
// it off to run rebuildHistoricalAggregateDate per date, the parity oracle.
var maintenanceAggregatesRange = true

// maintenanceAggregateChunkDates is the span of one aggregate maintenance unit
// (one cacheMu hold, one transaction). A unit that is rolled back or times out
// is retried as 8, then 1 dates.
var maintenanceAggregateChunkDates = 32

// maintenanceAggregateObserver, when set by a test, sees every attempted
// aggregate range unit with the dates it will actually write; an error fails
// the unit before any write.
var maintenanceAggregateObserver func(first, last string, eligible []string) error

// maintenanceAggregateBeforeLock, when set by a test, runs inside an aggregate
// unit's transaction after the gate read and before the journal row lock.
var maintenanceAggregateBeforeLock func(first, last string)

const (
	aggPointScope = "AND SUBSTRING(date,1,10) = ANY($2::text[])"
	aggHourScope  = "SUBSTRING(hour,1,10) = ANY($2::text[])"
)

// aggregateRangeDates lists the dates first..last inclusive.
func aggregateRangeDates(first, last string) ([]string, error) {
	var out []string
	for d := first; d <= last; {
		if err := validateCacheMaintenanceDate(d); err != nil {
			return nil, err
		}
		out = append(out, d)
		next, err := addDay(d)
		if err != nil {
			return nil, err
		}
		d = next
	}
	return out, nil
}

// rebuildHistoricalAggregateRange is rebuildHistoricalAggregateDate for the
// inclusive span first..last, with set-based SQL per metric. The caller holds
// cacheMu and passes the dates protected from this unit (a durable foreground
// flag or a process-local applied generation, read under the gate). The
// durable flags are read again under the journal row lock, and the eligible
// set (span minus protected dates) is applied to every delete, update, insert
// and repair acknowledgement; a protected date is never written.
func (s *DB) rebuildHistoricalAggregateRange(ctx context.Context, first, last string, protected map[string]bool) error {
	span, err := aggregateRangeDates(first, last)
	if err != nil {
		return err
	}
	tx, ok := s.pool.(*cacheTransaction)
	if !ok {
		return fmt.Errorf("aggregate range rebuild needs a maintenance transaction")
	}
	locked, err := lockCacheMaintenanceRow(ctx, tx)
	if err != nil {
		return err
	}
	eligible := make([]string, 0, len(span))
	for _, d := range span {
		if protected[d] || locked.ForegroundDates[d] {
			continue
		}
		eligible = append(eligible, d)
	}
	if maintenanceAggregateObserver != nil {
		if err := maintenanceAggregateObserver(first, last, eligible); err != nil {
			return err
		}
	}
	if len(eligible) == 0 {
		return nil
	}
	return s.rebuildHistoricalAggregateDates(ctx, eligible, first, last)
}

// rebuildHistoricalAggregateDates writes the historical aggregates of exactly
// the eligible dates (ascending, not necessarily contiguous). The caller holds
// cacheMu and the journal row lock in its maintenance transaction; first and
// last only label errors.
func (s *DB) rebuildHistoricalAggregateDates(ctx context.Context, eligible []string, first, last string) error {
	repair, err := s.prepareHRVRepairRange(ctx, eligible)
	if err != nil {
		return err
	}
	if err := s.clearWithdrawnStepHours(ctx, "AND substring(date,1,10)=ANY($1::text[])", eligible); err != nil {
		return err
	}
	if err := s.deleteOrphanHourlyRows(ctx, eligible); err != nil {
		return err
	}
	metrics, metricDates, err := s.listMetricDatesRange(ctx, eligible)
	if err != nil {
		return fmt.Errorf("list metrics for %s..%s: %w", first, last, err)
	}
	for _, metric := range metrics {
		// Only the dates on which the per-date lookup selects the metric: a
		// metric writer can read inputs stored under another name (step_count
		// reads its archive samples), so a wider scope would write rows the
		// per-date path never writes.
		if err := s.rebuildHistoricalHourlyMetricScoped(ctx, metric, aggPointScope, aggHourScope, metricDates[metric]); err != nil {
			return fmt.Errorf("hourly %s for %s..%s: %w", metric, first, last, err)
		}
	}
	for _, spec := range dailyMetricSpecs {
		if isSleepMetric(spec.metric) {
			continue
		}
		if err := s.rebuildHistoricalDailyMetricRange(ctx, eligible, spec.column, spec.metric); err != nil {
			return fmt.Errorf("daily %s (%s) for %s..%s: %w", spec.column, spec.metric, first, last, err)
		}
	}
	if err := s.rebuildHistoricalDailySleepBlockRange(ctx, eligible); err != nil {
		return fmt.Errorf("daily sleep block for %s..%s: %w", first, last, err)
	}
	if err := s.clearSleepBlockWithoutHours(ctx, eligible); err != nil {
		return err
	}
	if err := MarkMetricCatalogHoursChangedTx(ctx, s.pool); err != nil {
		return err
	}
	return s.acknowledgeHRVRepairRange(ctx, repair)
}

// listMetricDatesRange is listMetricNamesContext for a date set: the metrics in
// the same order, each with the dates (ascending) on which the per-date lookup
// selects it. It reads the state after the withdrawal cleanup, as the per-date
// path does; a unit's writes for one date never touch another date's rows.
func (s *DB) listMetricDatesRange(ctx context.Context, dates []string) ([]string, map[string][]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT metric_name, day FROM (
			SELECT metric_name, SUBSTRING(date, 1, 10) AS day FROM metric_points WHERE SUBSTRING(date, 1, 10) = ANY($1::text[])
			UNION
			SELECT metric_name, SUBSTRING(hour, 1, 10) FROM hourly_metrics WHERE SUBSTRING(hour, 1, 10) = ANY($1::text[])
		) m
		ORDER BY metric_name, day`, dates)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var metrics []string
	byMetric := map[string][]string{}
	for rows.Next() {
		var metric, day string
		if err := rows.Scan(&metric, &day); err != nil {
			return nil, nil, err
		}
		if _, seen := byMetric[metric]; !seen {
			metrics = append(metrics, metric)
		}
		byMetric[metric] = append(byMetric[metric], day)
	}
	return metrics, byMetric, rows.Err()
}

// prepareHRVRepairRange locks the pending repair markers of the dates (in key
// order) and removes only stale HRV values of exactly the marked dates. It
// returns the marked dates; acknowledgeHRVRepairRange consumes them in the same
// transaction.
func (s *DB) prepareHRVRepairRange(ctx context.Context, dates []string) ([]string, error) {
	keys := make([]string, len(dates))
	for i, d := range dates {
		keys[i] = hrvRepairKeyPrefix + d
	}
	rows, err := s.pool.Query(ctx, `SELECT SUBSTRING(key, $2::integer) FROM settings WHERE key = ANY($1::text[]) ORDER BY key FOR UPDATE`,
		keys, len(hrvRepairKeyPrefix)+1)
	if err != nil {
		return nil, err
	}
	var marked []string
	for rows.Next() {
		var date string
		if err := rows.Scan(&date); err != nil {
			rows.Close()
			return nil, err
		}
		marked = append(marked, date)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(marked) == 0 {
		return nil, nil
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM hourly_metrics WHERE metric_name='heart_rate_variability' AND SUBSTRING(hour,1,10)=ANY($1::text[])`, marked); err != nil {
		return nil, err
	}
	if _, err := s.pool.Exec(ctx, `UPDATE daily_scores SET hrv_avg=NULL WHERE date=ANY($1::text[])`, marked); err != nil {
		return nil, err
	}
	return marked, nil
}

func (s *DB) acknowledgeHRVRepairRange(ctx context.Context, marked []string) error {
	if len(marked) == 0 {
		return nil
	}
	keys := make([]string, len(marked))
	for i, d := range marked {
		keys[i] = hrvRepairKeyPrefix + d
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM settings WHERE key = ANY($1::text[])`, keys)
	return err
}

// rebuildHistoricalDailyMetricRange upserts the column for every date of the
// set that has input rows and clears it on a date without any, so a value whose
// source rows are gone does not survive the rebuild. The row itself stays.
func (s *DB) rebuildHistoricalDailyMetricRange(ctx context.Context, dates []string, col, metric string) error {
	if !allowedDailyMetricColumn(col) {
		return fmt.Errorf("unsupported daily metric column %q", col)
	}
	query := historicalDailyMetricSQL(metric, "AND "+aggHourScope)
	if !strings.Contains(query, "ANY($2::text[])") {
		return fmt.Errorf("daily %s query is not bounded by the date set", metric)
	}
	_, err := s.pool.Exec(ctx, `WITH fresh AS (SELECT t.day, t.val FROM (`+query+`) t(day, val)),
		written AS (
			INSERT INTO daily_scores (date, `+col+`, computed_at)
			SELECT day, val, NOW()::TEXT FROM fresh
			ON CONFLICT(date) DO UPDATE SET `+col+` = excluded.`+col+`, computed_at = excluded.computed_at
			RETURNING date)
		UPDATE daily_scores d SET `+col+` = NULL, computed_at = NOW()::TEXT
		 WHERE d.date = ANY($2::text[]) AND d.`+col+` IS NOT NULL
		   AND NOT EXISTS (SELECT 1 FROM fresh f WHERE f.day = d.date)`, metric, dates)
	return err
}

func (s *DB) rebuildHistoricalDailySleepBlockRange(ctx context.Context, dates []string) error {
	query := aggregateSQLWith("legacy_daily_sleep", map[string]string{
		"FROM_CLAUSE":               "AND SUBSTRING(hour,1,10) = ANY($1::text[])",
		"SLEEP_METRICS":             sqlStringList(sleepMetricNames),
		"SLEEP_TRADITIONAL_METRICS": sqlStringList(sleepTraditionalMetrics),
		"SLEEP_COARSE_METRICS":      sqlStringList(sleepCoarseMetrics),
		"SLEEP_PRIORITY_CASE":       sleepSourcePriorityCaseExpr("source"),
		"SLEEP_MIN_HOURS":           sqlPolicyNumber(sleepCrossValidationMinHours),
		"SLEEP_DIVERGENCE":          sqlPolicyNumber(sleepCrossValidationDivergence),
	})
	_, err := s.pool.Exec(ctx, query, dates)
	return err
}
