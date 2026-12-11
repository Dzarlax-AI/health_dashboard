package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// EarliestPlausibleHealthDate is the first day a health data point can
// plausibly carry. Clients occasionally send an epoch-zero timestamp
// (1970-01-01); such rows are junk and, if stored, stretch every full-history
// walk by decades of empty dates. Ingestion drops earlier points and range
// readers ignore earlier rows that were stored before this guard existed.
const EarliestPlausibleHealthDate = "2000-01-01"

// IsBeforeEarliestPlausibleHealthDate reports whether a stored-format date
// (YYYY-MM-DD prefix) is earlier than EarliestPlausibleHealthDate. Only a
// well-formed prefix that is a real calendar date is judged; anything else
// (malformed text, an impossible day) reports false and falls through to the
// caller's existing validation.
func IsBeforeEarliestPlausibleHealthDate(date string) bool {
	if len(date) < len(isoDate) {
		return false
	}
	prefix := date[:len(isoDate)]
	if prefix >= EarliestPlausibleHealthDate {
		return false
	}
	parsed, err := time.Parse(isoDate, prefix)
	return err == nil && parsed.Format(isoDate) == prefix
}

// CacheMaintenanceDateRange returns the inclusive lexical date range touched
// by either source points or daily cache rows. Callers walk each date in the
// range so gaps are repaired too. Dates before EarliestPlausibleHealthDate
// are ignored. A truly empty source and cache returns empty=true.
func (s *DB) CacheMaintenanceDateRange(ctx context.Context) (from, to string, empty bool, err error) {
	return cacheMaintenanceDateRange(ctx, s.pool)
}

type cacheRowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// cacheMaintenanceDateRange is CacheMaintenanceDateRange over any querier, so a
// journal transaction can take the same bounds a new begin would.
func cacheMaintenanceDateRange(ctx context.Context, q cacheRowQuerier) (from, to string, empty bool, err error) {
	var first, last sql.NullString
	err = q.QueryRow(ctx, `
		SELECT MIN(day), MAX(day)
		FROM (
			SELECT SUBSTRING(date, 1, 10) AS day FROM metric_points
			UNION ALL
			SELECT date AS day FROM daily_scores
		) dates
		-- Only well-formed pre-cutoff dates are ignored; a malformed bound
		-- still reaches BeginCacheMaintenance validation as on main.
		WHERE NOT (day ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$' AND day < $1)`, EarliestPlausibleHealthDate).Scan(&first, &last)
	if err != nil {
		return "", "", false, fmt.Errorf("read cache maintenance date range: %w", err)
	}
	if !first.Valid || !last.Valid {
		return "", "", true, nil
	}
	return first.String, last.String, false, nil
}

// RebuildHistoricalCacheDate rebuilds the legacy historical cache values for
// one date, using only bounded SQL. The caller owns cacheMu and any broader
// maintenance lock. The stages intentionally match the legacy backfill path:
// per-metric hourly aggregation (including unknown sleep metrics' legacy
// SUM/AVG classification), per-column daily aggregation, atomic sleep block,
// overnight baseline, then sustained HR load.
func (s *DB) RebuildHistoricalCacheDate(ctx context.Context, date string) error {
	return s.runCacheTransaction(ctx, func(unit *DB) error {
		if err := unit.rebuildHistoricalAggregateDate(ctx, date); err != nil {
			return err
		}
		if err := unit.refreshHistoricalAliasNeighbors(ctx, date); err != nil {
			return err
		}
		loc := unit.reportTZLocation()
		if err := unit.upsertBaselineHROvernightForDateContext(ctx, date, loc); err != nil {
			return err
		}
		_, err := unit.upsertSustainedHRLoadForDateContext(ctx, date, loc)
		return err
	})
}

func (s *DB) rebuildHistoricalAggregateDate(ctx context.Context, date string) error {
	if err := validateCacheMaintenanceDate(date); err != nil {
		return err
	}

	if _, err := lockCacheMaintenanceRow(ctx, s.pool.(*cacheTransaction)); err != nil {
		return err
	}
	repair, err := s.prepareHRVRepair(ctx, date)
	if err != nil {
		return err
	}
	if err := s.clearWithdrawnStepHours(ctx, "AND substring(date,1,10)=$1", date); err != nil {
		return err
	}
	if err := s.deleteOrphanHourlyRows(ctx, []string{date}); err != nil {
		return err
	}
	metrics, err := s.listMetricNamesContext(ctx, date)
	if err != nil {
		return fmt.Errorf("list metrics for %s: %w", date, err)
	}
	for _, metric := range metrics {
		if err := s.rebuildHistoricalHourlyMetric(ctx, date, metric); err != nil {
			return fmt.Errorf("hourly %s for %s: %w", metric, date, err)
		}
	}

	for _, spec := range dailyMetricSpecs {
		if isSleepMetric(spec.metric) {
			continue
		}
		if err := s.rebuildHistoricalDailyMetric(ctx, date, spec.column, spec.metric); err != nil {
			return fmt.Errorf("daily %s (%s) for %s: %w", spec.column, spec.metric, date, err)
		}
	}
	if err := s.rebuildHistoricalDailySleepBlock(ctx, date); err != nil {
		return fmt.Errorf("daily sleep block for %s: %w", date, err)
	}
	if err := s.clearSleepBlockWithoutHours(ctx, []string{date}); err != nil {
		return err
	}

	if err := MarkMetricCatalogHoursChangedTx(ctx, s.pool); err != nil {
		return err
	}
	if repair {
		return s.acknowledgeHRVRepair(ctx, date)
	}
	return nil
}

func validateCacheMaintenanceDate(date string) error {
	d, err := time.Parse("2006-01-02", date)
	if err != nil || d.Format("2006-01-02") != date {
		return fmt.Errorf("invalid cache maintenance date %q", date)
	}
	return nil
}

func (s *DB) listMetricNamesContext(ctx context.Context, date string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT metric_name FROM metric_points WHERE SUBSTRING(date, 1, 10) = $1
		UNION
		SELECT metric_name FROM hourly_metrics WHERE SUBSTRING(hour, 1, 10) = $1
		ORDER BY metric_name`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var metric string
		if err := rows.Scan(&metric); err != nil {
			return nil, err
		}
		out = append(out, metric)
	}
	return out, rows.Err()
}

// errAggregateSavepointFailed marks the sleep-hour rebuild's SAVEPOINT failing to
// open, roll back or release inside a maintenance unit; fatal like the others.
var errAggregateSavepointFailed = errors.New("aggregate rebuild savepoint failed; parent transaction must be rolled back")

func (s *DB) rebuildHistoricalHourlyMetric(ctx context.Context, date, metric string) error {
	return s.rebuildHistoricalHourlyMetricScoped(ctx, metric, "AND SUBSTRING(date,1,10) = $2", "SUBSTRING(hour,1,10) = $2", date)
}

// rebuildHistoricalHourlyMetricScoped is the hourly rebuild of one metric over a
// scope: pointScope restricts the source points and hourScope the stale sleep
// hours to delete; both use $2, whose value is scopeArg (one date, or the
// eligible date set of an aggregate range unit).
func (s *DB) rebuildHistoricalHourlyMetricScoped(ctx context.Context, metric, pointScope, hourScope string, scopeArg any) error {
	name := "legacy_hourly_avg"
	if aggFuncFor(metric) == "SUM" {
		name = "legacy_hourly_sum"
	}
	query := aggregateSQLWith(name, map[string]string{
		"SLEEP_DEDUP": sleepDedupClause(metric),
		"FROM_CLAUSE": pointScope,
	})
	if !isSleepMetric(metric) {
		_, err := s.execBriefingWrite(ctx, query, metric, scopeArg)
		return err
	}

	_, nested := s.pool.(*cacheTransaction)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		if nested { // SAVEPOINT inside a maintenance unit
			return fmt.Errorf("%w: begin: %w", errAggregateSavepointFailed, err)
		}
		return err
	}
	settled := false
	defer func() {
		if !settled { // a panic
			_ = rollbackWithCleanupTimeout(ctx, tx)
		}
	}()
	fail := func(workErr error) error {
		settled = true
		if rbErr := rollbackWithCleanupTimeout(ctx, tx); rbErr != nil && nested {
			return fmt.Errorf("%w: rollback failed: %w (after: %w)", errAggregateSavepointFailed, rbErr, workErr)
		}
		return workErr
	}
	if _, err := tx.Exec(ctx, `DELETE FROM hourly_metrics WHERE metric_name = $1 AND `+hourScope, metric, scopeArg); err != nil {
		return fail(fmt.Errorf("delete stale sleep hours: %w", err))
	}
	if _, err := tx.Exec(ctx, query, metric, scopeArg); err != nil {
		return fail(fmt.Errorf("insert sleep hours: %w", err))
	}
	settled = true
	if err := s.commitBriefingWrite(ctx, tx); err != nil {
		if nested { // RELEASE SAVEPOINT failed: the unit's transaction state is unknown
			return fmt.Errorf("%w: release: %w", errAggregateSavepointFailed, err)
		}
		return err
	}
	return nil
}

func (s *DB) rebuildHistoricalDailyMetric(ctx context.Context, date, col, metric string) error {
	if !allowedDailyMetricColumn(col) {
		return fmt.Errorf("unsupported daily metric column %q", col)
	}
	query := historicalDailyMetricSQL(metric, "AND SUBSTRING(hour,1,10) = $2")
	var resultDate string
	var value float64
	err := s.pool.QueryRow(ctx, query, metric, date).Scan(&resultDate, &value)
	if err == pgx.ErrNoRows {
		// No input rows left: clear a value whose sources are gone (see
		// cache_maintenance_orphans.go). The row and its other columns stay.
		_, err = s.execBriefingWrite(ctx, `UPDATE daily_scores SET `+col+` = NULL, computed_at = NOW()::TEXT WHERE date = $1 AND `+col+` IS NOT NULL`, date)
		return err
	}
	if err != nil {
		return err
	}
	if resultDate != date {
		return fmt.Errorf("bounded daily query returned unexpected date %q", resultDate)
	}
	_, err = s.execBriefingWrite(ctx, aggregateSQLWith("legacy_daily_upsert", map[string]string{"COLUMN": col}), resultDate, value)
	return err
}

func (s *DB) rebuildHistoricalDailySleepBlock(ctx context.Context, date string) error {
	query := aggregateSQLWith("legacy_daily_sleep", map[string]string{
		"FROM_CLAUSE":               "AND SUBSTRING(hour,1,10) = $1",
		"SLEEP_METRICS":             sqlStringList(sleepMetricNames),
		"SLEEP_TRADITIONAL_METRICS": sqlStringList(sleepTraditionalMetrics),
		"SLEEP_COARSE_METRICS":      sqlStringList(sleepCoarseMetrics),
		"SLEEP_PRIORITY_CASE":       sleepSourcePriorityCaseExpr("source"),
		"SLEEP_MIN_HOURS":           sqlPolicyNumber(sleepCrossValidationMinHours),
		"SLEEP_DIVERGENCE":          sqlPolicyNumber(sleepCrossValidationDivergence),
	})
	_, err := s.execBriefingWrite(ctx, query, date)
	return err
}
