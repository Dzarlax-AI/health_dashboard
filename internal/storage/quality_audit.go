package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"time"

	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
)

// QualityAuditEntry is one row of the impossible-values audit.
type QualityAuditEntry struct {
	Metric    string  `json:"metric"`
	Min       float64 `json:"min"`
	Max       float64 `json:"max"`
	BadCount  int     `json:"bad_count"`
	TotalRows int     `json:"total_rows"`
	Sample    float64 `json:"sample"` // an example bad value, for sanity-checking
}

// AuditImpossibleValues counts points already in metric_points whose qty
// values fall outside the configured physiological ranges (see
// internal/health/quality.go). Returns one entry per metric that *has* bad
// values; metrics that are clean are omitted to keep the response small.
//
// This is a one-shot diagnostic — not invoked automatically. Surfaced through
// /api/admin/quality-audit so we can decide whether a backfill cleanup is
// worth doing before flipping on stricter validation.
func (s *DB) AuditImpossibleValues() ([]QualityAuditEntry, error) {
	ctx, cancel := queryCtx()
	defer cancel()

	// Build the audit as one CTE-per-metric union — one round-trip beats N+1
	// queries, and the index on (metric_name) plus the BETWEEN bound makes
	// each branch a fast partial-index scan.
	type query struct {
		metric   string
		min, max float64
	}
	var qs []query
	for _, name := range auditedMetrics {
		min, max, ok := health.QualityRange(name)
		if !ok {
			continue
		}
		qs = append(qs, query{metric: name, min: min, max: max})
	}

	out := make([]QualityAuditEntry, 0, len(qs))
	for _, q := range qs {
		// Two simple count queries per metric. Keeps SQL readable; per-metric
		// runtime is already index-bounded.
		row := s.pool.QueryRow(ctx, `
			SELECT
				COUNT(*) FILTER (WHERE qty < $2 OR qty > $3),
				COUNT(*),
				COALESCE(MIN(qty) FILTER (WHERE qty < $2 OR qty > $3), 0)
			  FROM metric_points
			 WHERE metric_name = $1`,
			q.metric, q.min, q.max)
		var bad, total int
		var sample float64
		if err := row.Scan(&bad, &total, &sample); err != nil {
			continue
		}
		if bad == 0 {
			continue
		}
		out = append(out, QualityAuditEntry{
			Metric:    q.metric,
			Min:       q.min,
			Max:       q.max,
			BadCount:  bad,
			TotalRows: total,
			Sample:    sample,
		})
	}
	return out, nil
}

// QualityFixResult summarises the outcome of MarkExistingImpossible +
// MarkSuspectPoints. Used by /api/admin/quality-fix and the weekly digest.
type QualityFixResult struct {
	ImpossibleFlagged int            `json:"impossible_flagged"`
	SuspectFlagged    int            `json:"suspect_flagged"`
	PerMetric         map[string]int `json:"per_metric"` // metric → suspect count for the run
}

// MarkExistingImpossible scans all metric_points and sets quality='impossible'
// for rows whose qty falls outside the configured physiological range. Idempotent:
// re-running only updates rows that aren't already flagged. Returns the number
// of rows newly flagged.
//
// Use case: one-shot cleanup of legacy data ingested before the IsImpossible
// gate was added at the handler. After this runs, baselines that filter
// quality='ok' will exclude these points.
func (s *DB) MarkExistingImpossible() (int, error) {
	ctx, cancel := longCtx()
	defer cancel()

	total := 0
	affected := map[string]struct{}{}
	affectedMetrics := map[string][]string{}
	for _, name := range auditedMetrics {
		min, max, ok := health.QualityRange(name)
		if !ok {
			continue
		}
		s.cacheMu.Lock()
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			s.cacheMu.Unlock()
			return total, fmt.Errorf("begin mark impossible %s: %w", name, err)
		}
		// Match ingestion's journal-before-point lock order.
		state, err := lockCacheMaintenanceRow(ctx, tx)
		if err != nil {
			_ = tx.Rollback(ctx)
			s.cacheMu.Unlock()
			return total, fmt.Errorf("lock quality change journal: %w", err)
		}
		rows, err := tx.Query(ctx, `
			UPDATE metric_points
			   SET quality = 'impossible'
			 WHERE metric_name = $1
			   AND quality = 'ok'
			   AND (qty < $2 OR qty > $3)
			RETURNING SUBSTRING(date,1,10), qty > 0`, name, min, max)
		if err != nil {
			_ = tx.Rollback(ctx)
			s.cacheMu.Unlock()
			return total, fmt.Errorf("mark impossible %s: %w", name, err)
		}
		metricDates, projectionDates, metricCount, err := s.recordQualityChanges(ctx, tx, state, name, rows)
		if err != nil {
			_ = tx.Rollback(ctx)
			s.cacheMu.Unlock()
			return total, fmt.Errorf("record quality change for %s: %w", name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			s.cacheMu.Unlock()
			return total, fmt.Errorf("commit mark impossible %s: %w", name, err)
		}
		s.cacheMu.Unlock()
		for _, date := range metricDates {
			affected[date] = struct{}{}
		}
		if metricCount > 0 {
			affectedMetrics[name] = projectionDates
			total += metricCount
		}
	}
	if err := s.finalizeQualityChanges(ctx, affected, affectedMetrics); err != nil {
		return total, err
	}
	return total, nil
}

// MarkSuspectPoints sweeps the last `days` calendar days of metric_points and
// flags values that lie more than `sigma` standard deviations from the trailing
// 30-day per-metric baseline. The baseline excludes already-flagged rows
// (quality != 'ok') so a previously-suspect day doesn't re-poison its own check.
//
// This is run on demand from /admin and (eventually) on a daily timer. Cost
// per run: one query per audited metric, each bounded by index range scan on
// (metric_name, date). Per-metric cost is small even on the 3.7M-row table.
//
// `sigma` defaults to 3 if non-positive. `days` defaults to 7.
func (s *DB) MarkSuspectPoints(days int, sigma float64) (map[string]int, error) {
	if days <= 0 {
		days = 7
	}
	if sigma <= 0 {
		sigma = 3
	}
	ctx, cancel := longCtx()
	defer cancel()

	out := map[string]int{}
	affected := map[string]struct{}{}
	affectedMetrics := map[string][]string{}
	for _, name := range auditedMetrics {
		// Sleep_* and step_count are noisy by nature — z-score thresholds
		// flag legitimate variation. Skip until we have a per-metric tuned
		// sigma table; for now focus on the autonomic metrics where 3σ is
		// a well-established threshold (Plews 2014, Altini 2021).
		if !zScoreEligible[name] {
			continue
		}
		// Compute mean+sd over a 30-day baseline window (excluding flagged
		// rows), then UPDATE recent rows whose deviation exceeds sigma. CTE +
		// UPDATE-FROM keeps it one round-trip per metric.
		s.cacheMu.Lock()
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			s.cacheMu.Unlock()
			return out, fmt.Errorf("begin mark suspect %s: %w", name, err)
		}
		// Match ingestion's journal-before-point lock order.
		state, err := lockCacheMaintenanceRow(ctx, tx)
		if err != nil {
			_ = tx.Rollback(ctx)
			s.cacheMu.Unlock()
			return out, fmt.Errorf("lock quality change journal: %w", err)
		}
		rows, err := tx.Query(ctx, suspectPointsSQL(""), name, days, sigma)
		if err != nil {
			_ = tx.Rollback(ctx)
			s.cacheMu.Unlock()
			return out, fmt.Errorf("mark suspect %s: %w", name, err)
		}
		n := 0
		metricDates, projectionDates, n, err := s.recordQualityChanges(ctx, tx, state, name, rows)
		if err != nil {
			_ = tx.Rollback(ctx)
			s.cacheMu.Unlock()
			return out, fmt.Errorf("record quality change for %s: %w", name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			s.cacheMu.Unlock()
			return out, fmt.Errorf("commit mark suspect %s: %w", name, err)
		}
		s.cacheMu.Unlock()
		for _, date := range metricDates {
			affected[date] = struct{}{}
		}
		if n > 0 {
			out[name] = n
			affectedMetrics[name] = projectionDates
		}
	}
	if err := s.finalizeQualityChanges(ctx, affected, affectedMetrics); err != nil {
		return out, err
	}
	return out, nil
}

// SuspectSweepDays and SuspectSigma are the parameters of the nightly
// suspect sweep. The ingest-time check uses the same window and threshold, so
// it flags only what the next nightly sweep would flag.
const (
	SuspectSweepDays = 7
	SuspectSigma     = 3.0
)

// suspectPointsSQL is the one >sigma check shared by the nightly sweep and the
// ingest-time check: it flags ok points of metric $1 on dates within the last
// $2 days whose deviation from the trailing 30-day ok baseline exceeds $3
// standard deviations. scope may narrow the flagged rows (alias mp) with
// further parameters from $4 on. It returns each flagged row's local date and
// whether its quantity was positive.
func suspectPointsSQL(scope string) string {
	return `
			WITH baseline AS (
				SELECT AVG(qty)    AS mean,
				       STDDEV(qty) AS sd
				  FROM metric_points
				 WHERE metric_name = $1
				   AND quality    = 'ok'
				   AND SUBSTRING(date,1,10) >= TO_CHAR(NOW() - INTERVAL '30 days', 'YYYY-MM-DD')
			)
			UPDATE metric_points mp
			   SET quality = 'suspect'
			  FROM baseline b
			 WHERE mp.metric_name = $1
			   AND mp.quality     = 'ok'
			   AND b.sd IS NOT NULL
			   AND b.sd > 0
			   AND SUBSTRING(mp.date,1,10) >= TO_CHAR(NOW() - INTERVAL '1 day' * $2, 'YYYY-MM-DD')
			   AND ABS(mp.qty - b.mean) / b.sd > $3` + scope + `
			RETURNING SUBSTRING(mp.date,1,10), mp.qty > 0`
}

// qualityChanges is what a quality sweep changed for one metric: every
// affected date, the dates whose flagged rows were positive (they may have fed
// an aggregate), the row count and the daily withdrawal cells.
type qualityChanges struct {
	dates, positiveDates []string
	count                int
	withdrawals          []byte
}

// collectQualityChanges reads the rows returned by suspectPointsSQL (or the
// impossible sweep). The old quality is always ok for those rows. Only
// positive quantities could have contributed to an aggregate.
func collectQualityChanges(metric string, rows pgx.Rows) (qualityChanges, error) {
	defer rows.Close()
	all := map[string]struct{}{}
	valid := map[string]struct{}{}
	var out qualityChanges
	for rows.Next() {
		var date string
		var wasPositive bool
		if err := rows.Scan(&date, &wasPositive); err != nil {
			return qualityChanges{}, err
		}
		all[date] = struct{}{}
		if wasPositive {
			valid[date] = struct{}{}
		}
		out.count++
	}
	if err := rows.Err(); err != nil {
		return qualityChanges{}, err
	}
	rows.Close()
	out.dates = cacheDateSetKeys(all)
	out.positiveDates = cacheDateSetKeys(valid)
	sort.Strings(out.dates)
	sort.Strings(out.positiveDates)
	if len(out.positiveDates) != 0 {
		cells := make([][2]string, 0, len(out.positiveDates))
		for _, date := range out.positiveDates {
			cells = append(cells, [2]string{date, metric})
		}
		var err error
		if out.withdrawals, err = json.Marshal(cells); err != nil {
			return qualityChanges{}, err
		}
	}
	return out, nil
}

// recordQualityChanges journals one metric's sweep in the sweep transaction.
func (s *DB) recordQualityChanges(ctx context.Context, tx pgx.Tx, state CacheMaintenanceState, metric string, rows pgx.Rows) ([]string, []string, int, error) {
	changes, err := collectQualityChanges(metric, rows)
	if err != nil {
		return nil, nil, 0, err
	}
	var hrvDates []string
	if metric == "heart_rate_variability" {
		hrvDates = changes.positiveDates
	}
	err = s.recordCacheDirtyWithHRVRepairsTx(ctx, tx, state, changes.dates, hrvDates, changes.withdrawals)
	if metric == "heart_rate_variability" {
		return changes.dates, hrvDates, changes.count, err
	}
	return changes.dates, changes.dates, changes.count, err
}

// markIngestedSuspectTx runs the nightly suspect check on the autonomic points
// a record just wrote, inside the ingest transaction and before the day's
// cache refresh, so a same-day outlier never enters that day's aggregates.
// It is scoped to the record's rows on the affected dates within the sweep
// window; the nightly sweep stays as the safety net. Flagged positive rows
// become daily withdrawals (and HRV repairs) exactly as in the sweep. The
// affected dates are already dirty through the ingest itself.
func markIngestedSuspectTx(ctx context.Context, tx pgx.Tx, recordID int64, points []MetricPoint) (dailyPointRepairs, error) {
	byMetric := map[string]map[string]struct{}{}
	for _, point := range points {
		if !zScoreEligible[point.MetricName] || !(point.Qty > 0) || len(point.Date) < len(time.DateOnly) {
			continue
		}
		if byMetric[point.MetricName] == nil {
			byMetric[point.MetricName] = map[string]struct{}{}
		}
		byMetric[point.MetricName][point.Date[:len(time.DateOnly)]] = struct{}{}
	}
	var repairs dailyPointRepairs
	metrics := make([]string, 0, len(byMetric))
	for metric := range byMetric {
		metrics = append(metrics, metric)
	}
	sort.Strings(metrics)
	for _, metric := range metrics {
		dates := cacheDateSetKeys(byMetric[metric])
		sort.Strings(dates)
		rows, err := tx.Query(ctx, suspectPointsSQL(`
			   AND mp.health_record_id = $4
			   AND SUBSTRING(mp.date,1,10) = ANY($5::text[])`),
			metric, SuspectSweepDays, SuspectSigma, recordID, dates)
		if err != nil {
			return dailyPointRepairs{}, fmt.Errorf("ingest suspect check %s: %w", metric, err)
		}
		changes, err := collectQualityChanges(metric, rows)
		if err != nil {
			return dailyPointRepairs{}, fmt.Errorf("ingest suspect check %s: %w", metric, err)
		}
		if changes.count == 0 {
			continue
		}
		log.Printf("[QUALITY] ingest record=%d flagged %d suspect %s points on %v", recordID, changes.count, metric, changes.dates)
		if metric == "heart_rate_variability" {
			repairs.hrvDates = append(repairs.hrvDates, changes.positiveDates...)
		}
		if len(changes.withdrawals) != 0 {
			repairs.withdrawals = append(repairs.withdrawals, changes.withdrawals)
		}
	}
	return repairs, nil
}

func (s *DB) finalizeQualityChanges(ctx context.Context, affected map[string]struct{}, affectedMetrics map[string][]string) error {
	if len(affected) == 0 {
		return nil
	}
	dates := make([]string, 0, len(affected))
	for date := range affected {
		dates = append(dates, date)
	}
	sort.Strings(dates)
	s.cacheMu.Lock()
	if _, err := s.pool.Exec(ctx, `DELETE FROM ai_briefing_blocks WHERE date = ANY($1)`, dates); err != nil {
		s.cacheMu.Unlock()
		return fmt.Errorf("invalidate AI blocks after quality change: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM energy_snapshots WHERE date = ANY($1) AND 'backfilled' = ANY(flags)`, dates); err != nil {
		s.cacheMu.Unlock()
		return fmt.Errorf("invalidate backfilled energy snapshots after quality change: %w", err)
	}
	dailyColumns := map[string][]string{
		"heart_rate_variability":  {"readiness", "score_version"},
		"resting_heart_rate":      {"rhr_avg", "readiness", "score_version"},
		"oxygen_saturation":       {"spo2_avg"},
		"blood_oxygen_saturation": {"spo2_avg"},
		"respiratory_rate":        {"resp_avg"},
		"vo2_max":                 {"vo2_avg"},
	}
	// HRV has a durable repair marker. Step refresh needs the previous hour
	// to identify and clear a withdrawn source before selecting a fallback.
	for metric, metricDates := range affectedMetrics {
		if len(metricDates) == 0 {
			continue
		}
		if metric != "heart_rate_variability" && metric != "step_count" {
			if err := s.runCacheTransaction(ctx, func(unit *DB) error {
				if _, err := unit.pool.Exec(ctx, `DELETE FROM hourly_metrics WHERE metric_name=$1 AND SUBSTRING(hour,1,10)=ANY($2)`, metric, metricDates); err != nil {
					return err
				}
				return MarkMetricCatalogHoursChangedTx(ctx, unit.pool)
			}); err != nil {
				s.cacheMu.Unlock()
				return fmt.Errorf("clear hourly %s after quality change: %w", metric, err)
			}
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM minute_metrics WHERE metric_name=$1 AND SUBSTRING(minute,1,10)=ANY($2)`, metric, metricDates); err != nil {
			s.cacheMu.Unlock()
			return fmt.Errorf("clear minute %s after quality change: %w", metric, err)
		}
		for _, column := range dailyColumns[metric] {
			if _, err := s.pool.Exec(ctx, "UPDATE daily_scores SET "+column+"=NULL WHERE date = ANY($1)", metricDates); err != nil {
				s.cacheMu.Unlock()
				return fmt.Errorf("clear daily %s after quality change: %w", column, err)
			}
		}
	}
	s.cacheMu.Unlock()
	// Preserve the legacy best-effort immediate refresh behavior. Any failure
	// leaves the durable dirty dates in the journal for the cache coordinator.
	s.UpsertRecentCache(dates, true)
	return nil
}

func cacheDateSetKeys(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	return keys
}

// zScoreEligible lists metrics where a 3σ z-score sweep is meaningful. These
// are autonomic and physiological signals with a stable personal distribution.
// Behavioural metrics (steps, calories) have legitimately bimodal distributions
// (rest day vs active day) that confuse z-score — they belong in a different
// quality check.
var zScoreEligible = map[string]bool{
	"heart_rate_variability":  true,
	"resting_heart_rate":      true,
	"oxygen_saturation":       true,
	"blood_oxygen_saturation": true,
	"respiratory_rate":        true,
	"wrist_temperature":       true,
	"vo2_max":                 true,
	"body_mass":               true,
}

// auditedMetrics is the list of metrics we run the audit over. Kept here
// (rather than iterating the qualityRanges map directly) so we have a stable
// audit order and so we can tweak which metrics are user-visible without
// changing the validation map.
var auditedMetrics = []string{
	"heart_rate_variability",
	"heart_rate",
	"resting_heart_rate",
	"walking_heart_rate",
	"oxygen_saturation",
	"blood_oxygen_saturation",
	"respiratory_rate",
	"body_mass",
	"body_fat_percentage",
	"vo2_max",
	"step_count",
	"active_energy",
	"basal_energy_burned",
	"apple_exercise_time",
	"apple_stand_time",
	"flights_climbed",
	"sleep_total",
	"sleep_deep",
	"sleep_rem",
	"sleep_core",
	"sleep_awake",
	"wrist_temperature",
}
