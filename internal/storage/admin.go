package storage

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// TableStat holds row counts and date range for a pre-aggregated cache table.
type TableStat struct {
	Rows    int    `json:"rows"`
	Metrics int    `json:"metrics,omitempty"`
	Oldest  string `json:"oldest,omitempty"`
	Newest  string `json:"newest,omitempty"`
}

// CacheStatus is returned by GetCacheStatus and shown in the admin panel.
type CacheStatus struct {
	ScoreVersion int       `json:"score_version"`
	LastSync     string    `json:"last_sync,omitempty"`
	RawPoints    TableStat `json:"raw_points"`
	MinuteCache  TableStat `json:"minute_cache"`
	HourlyCache  TableStat `json:"hourly_cache"`
	DailyScores  TableStat `json:"daily_scores"`

	RedesignStorage RedesignStorageStatus `json:"redesign_storage"`

	// IngestReceipts counts accepted uploads whose processing is not clean.
	// Optional: omitted when the counters cannot be read.
	IngestReceipts *IngestReceiptStatus `json:"ingest_receipts,omitempty"`
}

// IngestReceiptStatus is the admin view of receipt processing (plan O7 A3).
type IngestReceiptStatus struct {
	// Pending receipts still wait for (re)processing by the replay.
	Pending int `json:"pending"`
	// PendingSleepPeriod are pending because a sleep period write failed;
	// the replay re-applies them.
	PendingSleepPeriod int `json:"pending_sleep_period"`
	// SleepPackageRejected receipts carried a sleep period package that was
	// rejected deterministically; processing_error names the dates.
	SleepPackageRejected int `json:"sleep_package_rejected"`
	// SleepBalanceDirtyDates changed periods still owe a balance recompute.
	SleepBalanceDirtyDates int `json:"sleep_balance_dirty_dates"`
}

// GetIngestReceiptStatus reads the receipt processing counters.
func (s *DB) GetIngestReceiptStatus(ctx context.Context) (*IngestReceiptStatus, error) {
	var status IngestReceiptStatus
	if err := s.pool.QueryRow(ctx, `SELECT
		COUNT(*) FILTER (WHERE processing_status='pending'),
		COUNT(*) FILTER (WHERE processing_status='pending' AND processing_error LIKE 'sleep_period_write_failed%'),
		COUNT(*) FILTER (WHERE processing_error LIKE 'sleep_package_rejected%')
		FROM health_records WHERE processing_status='pending' OR processing_error IS NOT NULL`).
		Scan(&status.Pending, &status.PendingSleepPeriod, &status.SleepPackageRejected); err != nil {
		return nil, err
	}
	dirty, err := s.PendingSleepBalanceDirtyDates(ctx)
	if err != nil {
		return nil, err
	}
	status.SleepBalanceDirtyDates = dirty
	return &status, nil
}

// RedesignStorageStatus surfaces the readiness-redesign schema health to
// admin tooling. Populated by GetCacheStatus via VerifyReadinessRedesignSchema.
// Phase 0 storage failures (missing tables, missing initial epoch) appear
// here so an operator can spot a broken provisioning without grepping logs.
type RedesignStorageStatus struct {
	Healthy bool   `json:"healthy"`
	Error   string `json:"error,omitempty"`
}

// DataGap represents a contiguous range of dates with missing or incomplete health data.
type DataGap struct {
	From         string `json:"from"`                    // first affected date (YYYY-MM-DD)
	To           string `json:"to"`                      // last affected date (YYYY-MM-DD)
	Days         int    `json:"days"`                    // number of affected days
	Partial      bool   `json:"partial,omitempty"`       // data exists but fewer than minHours recorded
	TodayMissing bool   `json:"today_missing,omitempty"` // no data received for today yet
}

// GetDataGaps returns date ranges where health data is missing or sparse in hourly_metrics.
// Looks back 12 months. Two kinds of gaps are detected:
//   - Complete: consecutive days with zero entries (≥ minGapDays)
//   - Partial: individual days with fewer than minHours distinct hours of data
func (s *DB) GetDataGaps(minGapDays, minHours int) ([]DataGap, error) {
	if minGapDays <= 0 {
		minGapDays = 2
	}
	if minHours <= 0 {
		minHours = 6
	}

	// Compute the 12-months-ago cutoff in Go and pass as parameter.
	tenantToday, _ := time.Parse("2006-01-02", s.Today())
	twelveMonthsAgo := tenantToday.AddDate(-1, 0, 0).Format("2006-01-02")

	// Fetch all days in the last 12 months with their hour counts.
	ctx, cancel := queryCtx()
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT SUBSTRING(hour,1,10) AS day, COUNT(DISTINCT SUBSTRING(hour,1,13)) AS hours
		FROM hourly_metrics
		WHERE SUBSTRING(hour,1,10) >= $1
		GROUP BY SUBSTRING(hour,1,10)
		ORDER BY SUBSTRING(hour,1,10)`, twelveMonthsAgo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type dayInfo struct {
		date  string
		hours int
	}
	var days []dayInfo
	for rows.Next() {
		var di dayInfo
		if err := rows.Scan(&di.date, &di.hours); err != nil {
			log.Printf("GetDataGaps scan: %v", err)
			continue
		}
		days = append(days, di)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("GetDataGaps iterate: %w", err)
	}
	if len(days) == 0 {
		return nil, nil
	}

	// Build a set of days that exist and their hour counts.
	dayMap := make(map[string]int, len(days))
	for _, d := range days {
		dayMap[d.date] = d.hours
	}

	minDate, _ := time.Parse("2006-01-02", days[0].date)
	maxDate, _ := time.Parse("2006-01-02", days[len(days)-1].date)
	// Don't flag today as partial — it's still in progress.
	today := tenantToday.Format("2006-01-02")

	var gaps []DataGap

	// Walk every calendar day in [minDate, yesterday] looking for complete gaps.
	// We stop at yesterday because today might still be in progress.
	yesterday := tenantToday.AddDate(0, 0, -1)
	walkEnd := maxDate
	if yesterday.Before(walkEnd) {
		walkEnd = yesterday
	}
	cur := minDate
	for !cur.After(walkEnd) {
		d := cur.Format("2006-01-02")
		if _, ok := dayMap[d]; !ok {
			// Start of a complete-missing run.
			runStart := cur
			for !cur.After(walkEnd) {
				d = cur.Format("2006-01-02")
				if _, ok := dayMap[d]; ok {
					break
				}
				cur = cur.AddDate(0, 0, 1)
			}
			runEnd := cur.AddDate(0, 0, -1)
			runDays := int(runEnd.Sub(runStart).Hours()/24) + 1
			if runDays >= minGapDays {
				gaps = append(gaps, DataGap{
					From: runStart.Format("2006-01-02"),
					To:   runEnd.Format("2006-01-02"),
					Days: runDays,
				})
			}
			continue
		}
		cur = cur.AddDate(0, 0, 1)
	}

	// Trailing gap: check if recent days (up to yesterday) have no data at all.
	if len(days) > 0 {
		lastT, _ := time.Parse("2006-01-02", days[len(days)-1].date)
		trailingDays := int(yesterday.Sub(lastT).Hours() / 24)
		if trailingDays >= minGapDays {
			gaps = append(gaps, DataGap{
				From: lastT.AddDate(0, 0, 1).Format("2006-01-02"),
				To:   yesterday.Format("2006-01-02"),
				Days: trailingDays,
			})
		}
	}

	// Partial days: present in hourly_metrics but with fewer than minHours hours.
	for _, di := range days {
		if di.date == today {
			continue
		}
		if di.hours < minHours {
			gaps = append(gaps, DataGap{
				From:    di.date,
				To:      di.date,
				Days:    1,
				Partial: true,
			})
		}
	}

	// Today: flag if no data at all has been received yet.
	if _, hasToday := dayMap[today]; !hasToday {
		gaps = append(gaps, DataGap{
			From:         today,
			To:           today,
			Days:         1,
			TodayMissing: true,
		})
	}

	return gaps, nil
}

// RemoveAutoExportForRange deletes metric_points from Health Auto Export
// for the given date range. Called before import backfill so that Apple Health
// export (ground truth) replaces potentially inaccurate Auto Export data.
func (s *DB) RemoveAutoExportForRange(from, to string) {
	ctx, cancel := queryCtx()
	defer cancel()
	if err := validateDateRange(from, to); err != nil {
		log.Printf("remove auto-export [%s,%s]: %v", from, to, err)
		return
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		log.Printf("remove auto-export [%s,%s]: begin transaction: %v", from, to, err)
		return
	}
	defer tx.Rollback(ctx)
	// Serialize this deletion with the journal before changing point rows.
	state, err := lockCacheMaintenanceRow(ctx, tx)
	if err != nil {
		log.Printf("remove auto-export [%s,%s]: lock cache journal: %v", from, to, err)
		return
	}
	var changedStepDays []string
	if err := tx.QueryRow(ctx, `select array(select distinct substring(p.date,1,10) from metric_points p
		join health_records r on r.id=p.health_record_id
		where p.metric_name in `+storedStepsSQL+` and substring(p.date,1,10) between $1 and $2
		and r.automation_name in ('Health dash - Hourly','Health dash - Vitals'))`, from, to).Scan(&changedStepDays); err != nil {
		log.Printf("remove auto-export [%s,%s]: step dates: %v", from, to, err)
		return
	}
	aliases, err := stepAliasDates(ctx, tx, changedStepDays)
	if err != nil {
		log.Printf("remove auto-export [%s,%s]: step aliases: %v", from, to, err)
		return
	}
	var dates, hrvDates, sleepDates []string
	var removed int64
	var stepCells, withdrawals []byte
	err = tx.QueryRow(ctx, `
        WITH removed AS (
            DELETE FROM metric_points
            WHERE health_record_id IN (
                SELECT id FROM health_records
                WHERE automation_name IN ('Health dash - Hourly', 'Health dash - Vitals')
            )
            AND SUBSTRING(date,1,10) BETWEEN $1 AND $2
            RETURNING SUBSTRING(date,1,10) AS day, SUBSTRING(date,1,16) AS minute, source, metric_name, qty, quality, origin, health_record_id
        )
        SELECT count(*), array_agg(DISTINCT day),
               array_agg(DISTINCT day) FILTER (WHERE metric_name='heart_rate_variability'
                                               AND quality='ok' AND qty>0),
               jsonb_agg(DISTINCT jsonb_build_array(minute,coalesce(source,'')))
                   FILTER (WHERE `+usableStepPointSQL("removed")+`),
               jsonb_agg(DISTINCT jsonb_build_array(day,metric_name))
                   FILTER (WHERE quality='ok' AND qty>0 AND metric_name IN `+hdbtDailyWithdrawalMetrics+`),
               array_agg(DISTINCT day) FILTER (WHERE metric_name IN `+sleepSegmentMetricsSQL+`)
        FROM removed`, from, to).Scan(&removed, &dates, &hrvDates, &stepCells, &withdrawals, &sleepDates)
	if err != nil {
		log.Printf("remove auto-export [%s,%s]: %v", from, to, err)
		return
	}
	if err := repairWithdrawnSteps(ctx, tx, stepCells, nil); err != nil {
		log.Printf("remove auto-export [%s,%s]: %v", from, to, err)
		return
	}
	if err := refreshStepAliasDates(ctx, tx, aliases); err != nil {
		log.Printf("remove auto-export [%s,%s]: refresh aliases: %v", from, to, err)
		return
	}
	if err := s.recordCacheDirtyWithHRVRepairsTx(ctx, tx, state, append(append(dates, aliases...), daysBefore(sleepDates)...), hrvDates, withdrawals); err != nil {
		log.Printf("remove auto-export [%s,%s]: mark cache dates dirty: %v", from, to, err)
		return
	}
	if err := s.commitBriefingWrite(ctx, tx); err != nil {
		log.Printf("remove auto-export [%s,%s]: commit: %v", from, to, err)
		return
	}
	log.Printf("removed %d Auto Export points for %s … %s", removed, from, to)
}

// rebuildableDailyColumns are the daily_scores columns the cache pipeline
// recomputes from metric_points: the aggregate metric columns (aggregate
// phase), readiness and its version (derived phase), the overnight baseline
// (baseline phase) and the sustained HR load with its stress flags (sustained
// phase). Daily steps are not cleared either: they follow the step hours,
// which invalidation keeps (a legacy step hour can be the last record of its
// steps), and the recompute rebuilds them from the surviving hours. The legacy
// Energy columns are not among them. They hold the legacy
// EnergyBank as the day's last briefing computed it ("today so far" inputs at
// that moment); the inputs are not retained (the energy_legacy decision
// receipts start in 2026-06 and cover only some days), and the writer was
// live-only and is retired since grid rule 6: the columns are frozen history.
// A cleared Energy column is therefore lost, so callers clear columns and
// never delete daily rows.
var rebuildableDailyColumns = []string{
	"hrv_avg", "rhr_avg", "sleep_total", "sleep_deep", "sleep_rem", "sleep_core", "sleep_awake", "sleep_unspecified",
	"calories", "exercise_min", "spo2_avg", "vo2_avg", "resp_avg",
	"readiness", "score_version", "baseline_hr_overnight", "sustained_hr_load", "stress_flags",
}

var clearRebuildableDailyColumnsSQL = func() string {
	sets := make([]string, 0, len(rebuildableDailyColumns)+1)
	for _, col := range rebuildableDailyColumns {
		sets = append(sets, col+" = NULL")
	}
	sets = append(sets, "computed_at = NOW()::TEXT")
	return "UPDATE daily_scores SET " + strings.Join(sets, ", ")
}()

// InvalidateDateRangeAggregates deletes the non-step hourly rows and clears
// the recomputable daily columns for [from, to] (inclusive, YYYY-MM-DD) so that the
// next backfill recomputes them from metric_points. Daily rows are kept so the
// legacy Energy snapshots on them survive.
func (s *DB) InvalidateDateRangeAggregates(from, to string) {
	ctx, cancel := queryCtx()
	defer cancel()
	if err := validateDateRange(from, to); err != nil {
		log.Printf("invalidate aggregates [%s,%s]: %v", from, to, err)
		return
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		log.Printf("invalidate aggregates [%s,%s]: begin transaction: %v", from, to, err)
		return
	}
	defer tx.Rollback(ctx)
	dates, err := selectCacheDates(ctx, tx, `
		SELECT DISTINCT SUBSTRING(date,1,10) FROM metric_points
		 WHERE SUBSTRING(date,1,10) >= $1 AND SUBSTRING(date,1,10) <= $2`, from, to)
	if err != nil {
		log.Printf("invalidate aggregates [%s,%s]: read affected dates: %v", from, to, err)
		return
	}
	if err := s.MarkCacheDirtyTx(ctx, tx, dates); err != nil {
		log.Printf("invalidate aggregates [%s,%s]: mark cache dates dirty: %v", from, to, err)
		return
	}
	if _, err := tx.Exec(ctx,
		// step_count hours stay: a legacy step hour can be the last record of
		// its measurements, and the recompute replaces or withdraws it through
		// the step evidence rules (docs/CALCULATION_UPDATES.md).
		"DELETE FROM hourly_metrics WHERE SUBSTRING(hour,1,10) >= $1 AND SUBSTRING(hour,1,10) <= $2 AND metric_name <> 'step_count'", from, to,
	); err != nil {
		log.Printf("invalidate hourly_metrics [%s,%s]: %v", from, to, err)
		return
	}
	// Clear every recomputable column but keep the rows: the legacy Energy
	// columns (energy_capacity, energy_eod_current, energy_drain,
	// energy_verdict) are observed end-of-day snapshots of that day's
	// briefing, and no recompute can rebuild them (see rebuildableDailyColumns).
	if _, err := tx.Exec(ctx, clearRebuildableDailyColumnsSQL+" WHERE date >= $1 AND date <= $2", from, to); err != nil {
		log.Printf("invalidate daily_scores [%s,%s]: %v", from, to, err)
		return
	}
	if err := MarkMetricCatalogHoursChangedTx(ctx, tx); err != nil {
		log.Printf("invalidate aggregate catalog: %v", err)
		return
	}
	if err := s.commitBriefingWrite(ctx, tx); err != nil {
		log.Printf("invalidate aggregates [%s,%s]: commit: %v", from, to, err)
	}
}

func validateDateRange(from, to string) error {
	if err := validateCacheDate(from); err != nil {
		return err
	}
	if err := validateCacheDate(to); err != nil {
		return err
	}
	if from > to {
		return errors.New("date range starts after it ends")
	}
	return nil
}

func selectCacheDates(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var dates []string
	for rows.Next() {
		var date string
		if err := rows.Scan(&date); err != nil {
			return nil, err
		}
		dates = append(dates, date)
	}
	return dates, rows.Err()
}

// GetCacheStatus returns row counts and date ranges for all cache tables.
func (s *DB) GetCacheStatus() (*CacheStatus, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	cs := &CacheStatus{ScoreVersion: ScoreVersion}

	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM metric_points`).Scan(&cs.RawPoints.Rows); err != nil {
		log.Printf("GetCacheStatus raw count: %v", err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(DISTINCT metric_name) FROM hourly_metrics`).Scan(&cs.RawPoints.Metrics); err != nil {
		log.Printf("GetCacheStatus metric count: %v", err)
	}

	if err := s.pool.QueryRow(ctx,
		`SELECT COUNT(*), MIN(hour), MAX(hour) FROM hourly_metrics`,
	).Scan(&cs.HourlyCache.Rows, &cs.HourlyCache.Oldest, &cs.HourlyCache.Newest); err != nil {
		log.Printf("GetCacheStatus hourly: %v", err)
	}

	if err := s.pool.QueryRow(ctx,
		`SELECT COUNT(*), MIN(date), MAX(date) FROM daily_scores`,
	).Scan(&cs.DailyScores.Rows, &cs.DailyScores.Oldest, &cs.DailyScores.Newest); err != nil {
		log.Printf("GetCacheStatus daily: %v", err)
	}

	if err := s.pool.QueryRow(ctx,
		`SELECT MAX(received_at) FROM health_records`,
	).Scan(&cs.LastSync); err != nil {
		log.Printf("GetCacheStatus last sync: %v", err)
	}

	if receipts, err := s.GetIngestReceiptStatus(ctx); err != nil {
		log.Printf("GetCacheStatus ingest receipts: %v", err)
	} else {
		cs.IngestReceipts = receipts
	}

	if err := s.VerifyReadinessRedesignSchema(); err != nil {
		cs.RedesignStorage = RedesignStorageStatus{Healthy: false, Error: err.Error()}
	} else {
		cs.RedesignStorage = RedesignStorageStatus{Healthy: true}
	}

	return cs, nil
}
