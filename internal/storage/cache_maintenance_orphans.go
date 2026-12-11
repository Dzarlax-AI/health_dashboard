package storage

import (
	"context"
	"fmt"
	"strings"
)

// The historical aggregate rebuild upserts hourly and daily rows from the
// points that still exist. Without the statements below, an hour whose points
// were deleted (an XML import dropped, a receipt removed by hand) kept its old
// hourly row, and the daily column it fed kept its old value, through every
// later full recompute.
//
// Within the dates a unit rebuilds, the rebuild therefore removes:
//   - every non-step hourly row whose (metric, wall hour, source) cell has no
//     stored point at all (any quality, any quantity). Cells with a point keep
//     the established upsert rule, and quality withdrawals keep their own path;
//   - each daily metric column whose rebuild query returns no row for the date;
//   - the daily sleep block of a date that has no sleep hourly row left.
//
// step_count hours are deliberately kept: a legacy step hour can be the last
// record of its measurements and is only replaced or withdrawn through the
// step evidence rules (docs/CALCULATION_UPDATES.md "Legacy hourly keys"). A
// bulk deletion of step points must withdraw their hours explicitly.
//
// Rows of daily_scores are never deleted: the legacy Energy columns on them
// are observed snapshots that no recompute can rebuild.

// orphanHourlyRowsSQL deletes non-step hourly cells without any stored point,
// on the dates in $1. step_count is excluded (see above).
const orphanHourlyRowsSQL = `
	DELETE FROM hourly_metrics h
	 WHERE SUBSTRING(h.hour,1,10) = ANY($1::text[])
	   AND h.metric_name <> 'step_count'
	   AND NOT EXISTS (
	       SELECT 1 FROM metric_points p
	        WHERE p.metric_name = h.metric_name
	          AND SUBSTRING(p.date,1,13) = SUBSTRING(h.hour,1,13)
	          AND COALESCE(p.source,'') = COALESCE(h.source,''))`

func (s *DB) deleteOrphanHourlyRows(ctx context.Context, dates []string) error {
	if len(dates) == 0 {
		return nil
	}
	if _, err := s.execBriefingWrite(ctx, orphanHourlyRowsSQL, dates); err != nil {
		return fmt.Errorf("delete hourly rows without points: %w", err)
	}
	return nil
}

// clearSleepBlockWithoutHours nulls the daily sleep columns of the dates in
// dates that have no sleep hourly row left. A date with sleep hours keeps the
// legacy selection, including its retained block for an incomplete pick.
func (s *DB) clearSleepBlockWithoutHours(ctx context.Context, dates []string) error {
	if len(dates) == 0 {
		return nil
	}
	_, err := s.execBriefingWrite(ctx, `
		UPDATE daily_scores d
		   SET sleep_total=NULL, sleep_deep=NULL, sleep_rem=NULL, sleep_core=NULL,
		       sleep_awake=NULL, sleep_unspecified=NULL, computed_at=NOW()::TEXT
		 WHERE d.date = ANY($1::text[])
		   AND (d.sleep_total IS NOT NULL OR d.sleep_deep IS NOT NULL OR d.sleep_rem IS NOT NULL
		        OR d.sleep_core IS NOT NULL OR d.sleep_awake IS NOT NULL OR d.sleep_unspecified IS NOT NULL)
		   AND NOT EXISTS (
		       SELECT 1 FROM hourly_metrics h
		        WHERE SUBSTRING(h.hour,1,10) = d.date
		          AND h.metric_name IN (`+sqlStringList(sleepMetricNames)+`))`, dates)
	if err != nil {
		return fmt.Errorf("clear daily sleep without hours: %w", err)
	}
	return nil
}

// clearDailyMetricsWithoutInputs nulls each non-sleep daily metric column of
// the dates in dates whose historical daily query returns no row, i.e. whose
// inputs are gone. It never writes a value: the live writer, which keeps
// the previous value when its fresh value is missing, stays the writer of
// record for the columns that still have inputs (catch-up, see
// cache_maintenance_catchup.go).
func (s *DB) clearDailyMetricsWithoutInputs(ctx context.Context, dates []string) error {
	if len(dates) == 0 {
		return nil
	}
	for _, spec := range dailyMetricSpecs {
		if isSleepMetric(spec.metric) {
			continue
		}
		if !allowedDailyMetricColumn(spec.column) {
			return fmt.Errorf("unsupported daily metric column %q", spec.column)
		}
		query := historicalDailyMetricSQL(spec.metric, "AND "+aggHourScope)
		if !strings.Contains(query, "ANY($2::text[])") {
			return fmt.Errorf("daily %s query is not bounded by the date set", spec.metric)
		}
		if _, err := s.execBriefingWrite(ctx, `UPDATE daily_scores d SET `+spec.column+` = NULL, computed_at = NOW()::TEXT
			 WHERE d.date = ANY($2::text[]) AND d.`+spec.column+` IS NOT NULL
			   AND NOT EXISTS (SELECT 1 FROM (`+query+`) t(day, val) WHERE t.day = d.date)`, spec.metric, dates); err != nil {
			return fmt.Errorf("clear daily %s without inputs: %w", spec.column, err)
		}
	}
	return nil
}
