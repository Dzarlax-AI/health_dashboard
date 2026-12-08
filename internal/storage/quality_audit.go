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

// MarkSuspectPoints runs the nightly suspect sweep as of the tenant-local
// today. See MarkSuspectPointsAsOf.
func (s *DB) MarkSuspectPoints(days int, sigma float64) (map[string]int, error) {
	ctx, cancel := queryCtx()
	runDate := s.TodayContext(ctx)
	cancel()
	return s.MarkSuspectPointsAsOf(runDate, days, sigma)
}

// MarkSuspectPointsAsOf is the nightly suspect sweep for the nominal run date
// runDate (tenant-local YYYY-MM-DD). It evaluates the local dates
// runDate-days .. runDate in ascending order with suspectPointsSQL: every ok
// point of a z-eligible metric is compared with the trailing ok baseline of
// the same metric and the same source on the 30 dates before its own date.
//
// Ordering rule: a date's verdicts depend only on the ok/suspect state of
// earlier dates, so evaluating dates in ascending order makes the result a
// pure function of the stored points. Sequential nightly runs over nominal
// dates R1..Rn therefore flag exactly what one replay of the dates R1-days ..
// Rn flags (ReplaySuspectPoints). Points that arrive late for an earlier date
// can only add flags to later dates in later runs (flags are never cleared
// by the sweep); ReevaluateSuspectFlags restores the replay result.
//
// `sigma` defaults to 3 if non-positive. `days` defaults to 7.
func (s *DB) MarkSuspectPointsAsOf(runDate string, days int, sigma float64) (map[string]int, error) {
	if days <= 0 {
		days = SuspectSweepDays
	}
	run, err := time.Parse(time.DateOnly, runDate)
	if err != nil {
		return nil, fmt.Errorf("suspect sweep run date %q: %w", runDate, err)
	}
	return s.markSuspectRange(run.AddDate(0, 0, -days).Format(time.DateOnly), runDate, sigma)
}

// ReplaySuspectPoints evaluates the local dates from..to (inclusive) in
// ascending order exactly as consecutive nightly sweeps would. It only adds
// flags; it does not clear existing ones.
func (s *DB) ReplaySuspectPoints(from, to string, sigma float64) (map[string]int, error) {
	if _, err := time.Parse(time.DateOnly, from); err != nil {
		return nil, fmt.Errorf("suspect replay from %q: %w", from, err)
	}
	if _, err := time.Parse(time.DateOnly, to); err != nil {
		return nil, fmt.Errorf("suspect replay to %q: %w", to, err)
	}
	return s.markSuspectRange(from, to, sigma)
}

func (s *DB) markSuspectRange(from, to string, sigma float64) (map[string]int, error) {
	if sigma <= 0 {
		sigma = SuspectSigma
	}
	ctx, cancel := longCtx()
	defer cancel()

	out := map[string]int{}
	affected := map[string]struct{}{}
	affectedMetrics := map[string][]string{}
	for _, name := range auditedMetrics {
		// Sleep_* and step_count are noisy by nature — z-score thresholds
		// flag legitimate variation; body_mass and vo2_max are excluded
		// (see zScoreEligible).
		if !zScoreEligible[name] {
			continue
		}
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
		dates, err := suspectCandidateDates(ctx, tx, "metric_points", name, from, to)
		if err != nil {
			_ = tx.Rollback(ctx)
			s.cacheMu.Unlock()
			return out, fmt.Errorf("mark suspect %s: %w", name, err)
		}
		changes, err := markSuspectDatesTx(ctx, tx, "metric_points", name, dates, sigma, "")
		if err != nil {
			_ = tx.Rollback(ctx)
			s.cacheMu.Unlock()
			return out, fmt.Errorf("mark suspect %s: %w", name, err)
		}
		metricDates, projectionDates, n, err := s.recordCollectedQualityChanges(ctx, tx, state, name, changes)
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
// SuspectBaselineDays is the trailing baseline window before a point's own
// date. SuspectMinBaselineDates is the fewest distinct dates with ok points
// of the same source that a baseline needs before it may flag anything, so a
// new device is not judged against two or three of its own first values.
const (
	SuspectSweepDays        = 7
	SuspectSigma            = 3.0
	SuspectBaselineDays     = 30
	SuspectMinBaselineDates = 7
)

// suspectPointsSQL is the one >sigma check shared by the nightly sweep, the
// ingest-time check and the re-evaluation replay. For metric $1 it flags the
// ok points of table (alias mp) on the local date $2 whose deviation from
// their own baseline exceeds $4 standard deviations. The baseline is
// leave-date-out and per source: ok points of the same metric and the same
// source on the local dates $3 .. $2-1 (the SuspectBaselineDays before the
// point's date). Excluding the whole date, not only the point, keeps the
// verdict independent of the order in which same-day points arrive and stops
// a same-day cluster of outliers from widening its own baseline. A baseline
// needs at least $5 distinct dates and a positive SD. scope may narrow the
// flagged rows with further parameters from $6 on. It returns each flagged
// row's local date and whether its quantity was positive.
func suspectPointsSQL(table, scope string) string {
	return `
			WITH baseline AS (
				SELECT source,
				       AVG(qty)    AS mean,
				       STDDEV(qty) AS sd,
				       COUNT(DISTINCT SUBSTRING(date,1,10)) AS days
				  FROM ` + table + `
				 WHERE metric_name = $1
				   AND quality    = 'ok'
				   AND SUBSTRING(date,1,10) >= $3
				   AND SUBSTRING(date,1,10) <  $2
				 GROUP BY source
			)
			UPDATE ` + table + ` mp
			   SET quality = 'suspect'
			  FROM baseline b
			 WHERE mp.metric_name = $1
			   AND mp.quality     = 'ok'
			   AND SUBSTRING(mp.date,1,10) = $2
			   AND mp.source IS NOT DISTINCT FROM b.source
			   AND b.days >= $5
			   AND b.sd IS NOT NULL
			   AND b.sd > 0
			   AND ABS(mp.qty - b.mean) / b.sd > $4` + scope + `
			RETURNING SUBSTRING(mp.date,1,10), mp.qty > 0`
}

// suspectBaselineFrom is the first local date of the baseline of date day.
func suspectBaselineFrom(day string) (string, error) {
	d, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return "", err
	}
	return d.AddDate(0, 0, -SuspectBaselineDays).Format(time.DateOnly), nil
}

// suspectCandidateDates lists the local dates from..to that hold ok points of
// metric, ascending.
func suspectCandidateDates(ctx context.Context, tx pgx.Tx, table, metric, from, to string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT SUBSTRING(date,1,10) AS day FROM `+table+`
		 WHERE metric_name=$1 AND quality='ok'
		   AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3
		 ORDER BY day`, metric, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var dates []string
	for rows.Next() {
		var day string
		if err := rows.Scan(&day); err != nil {
			return nil, err
		}
		dates = append(dates, day)
	}
	return dates, rows.Err()
}

// markSuspectDatesTx applies suspectPointsSQL to dates in ascending order and
// collects what it flagged.
func markSuspectDatesTx(ctx context.Context, tx pgx.Tx, table, metric string, dates []string, sigma float64, scope string, scopeArgs ...any) (qualityChanges, error) {
	ordered := append([]string(nil), dates...)
	sort.Strings(ordered)
	var all qualityChanges
	for _, day := range ordered {
		from, err := suspectBaselineFrom(day)
		if err != nil {
			return qualityChanges{}, fmt.Errorf("suspect date %q: %w", day, err)
		}
		args := append([]any{metric, day, from, sigma, SuspectMinBaselineDates}, scopeArgs...)
		rows, err := tx.Query(ctx, suspectPointsSQL(table, scope), args...)
		if err != nil {
			return qualityChanges{}, err
		}
		changes, err := collectQualityChanges(metric, rows)
		if err != nil {
			return qualityChanges{}, err
		}
		all = mergeQualityChanges(metric, all, changes)
	}
	return all, nil
}

// mergeQualityChanges joins the per-date results of one metric.
func mergeQualityChanges(metric string, a, b qualityChanges) qualityChanges {
	if b.count == 0 {
		return a
	}
	out := qualityChanges{count: a.count + b.count}
	out.dates = uniqueSortedDates(append(append([]string(nil), a.dates...), b.dates...))
	out.positiveDates = uniqueSortedDates(append(append([]string(nil), a.positiveDates...), b.positiveDates...))
	out.withdrawals = withdrawalCells(metric, out.positiveDates)
	return out
}

func uniqueSortedDates(dates []string) []string {
	set := map[string]struct{}{}
	for _, d := range dates {
		set[d] = struct{}{}
	}
	out := cacheDateSetKeys(set)
	sort.Strings(out)
	return out
}

// withdrawalCells encodes the daily (date, metric) cells that lost points.
func withdrawalCells(metric string, dates []string) []byte {
	if len(dates) == 0 {
		return nil
	}
	cells := make([][2]string, 0, len(dates))
	for _, date := range dates {
		cells = append(cells, [2]string{date, metric})
	}
	raw, _ := json.Marshal(cells)
	return raw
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
	out.withdrawals = withdrawalCells(metric, out.positiveDates)
	return out, nil
}

// recordQualityChanges journals one metric's sweep in the sweep transaction.
func (s *DB) recordQualityChanges(ctx context.Context, tx pgx.Tx, state CacheMaintenanceState, metric string, rows pgx.Rows) ([]string, []string, int, error) {
	changes, err := collectQualityChanges(metric, rows)
	if err != nil {
		return nil, nil, 0, err
	}
	return s.recordCollectedQualityChanges(ctx, tx, state, metric, changes)
}

// recordCollectedQualityChanges journals already collected changes.
func (s *DB) recordCollectedQualityChanges(ctx context.Context, tx pgx.Tx, state CacheMaintenanceState, metric string, changes qualityChanges) ([]string, []string, int, error) {
	var err error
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
// window (tenant-local today-SuspectSweepDays .. today), evaluated in
// ascending date order with the sweep's own SQL; the nightly sweep stays as
// the safety net. Flagged positive rows become daily withdrawals (and HRV
// repairs) exactly as in the sweep. The affected dates are already dirty
// through the ingest itself.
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
	if len(byMetric) == 0 {
		return dailyPointRepairs{}, nil
	}
	loc, err := reportLocation(ctx, tx)
	if err != nil {
		return dailyPointRepairs{}, fmt.Errorf("ingest suspect check timezone: %w", err)
	}
	now := time.Now().In(loc)
	today := now.Format(time.DateOnly)
	first := time.Date(now.Year(), now.Month(), now.Day()-SuspectSweepDays, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
	var repairs dailyPointRepairs
	metrics := make([]string, 0, len(byMetric))
	for metric := range byMetric {
		metrics = append(metrics, metric)
	}
	sort.Strings(metrics)
	for _, metric := range metrics {
		var dates []string
		for day := range byMetric[metric] {
			if day >= first && day <= today {
				dates = append(dates, day)
			}
		}
		if len(dates) == 0 {
			continue
		}
		changes, err := markSuspectDatesTx(ctx, tx, "metric_points", metric, dates, SuspectSigma, `
			   AND mp.health_record_id = $6`, recordID)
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
//
// body_mass and vo2_max are deliberately not eligible (stage 3, D-4). Neither
// is a nightly autonomic signal: weight is a few readings a week whose 30-day
// SD is small, so a real fast change or a different scale reads as > 3σ, and
// VO2 max is a sparse device estimate that steps when the algorithm or device
// changes. Both keep the hard-impossible ranges in internal/health/quality.go.
// retiredSuspectMetrics lists them so ReevaluateSuspectFlags can return their
// old flags to ok.
var zScoreEligible = map[string]bool{
	"heart_rate_variability":  true,
	"resting_heart_rate":      true,
	"oxygen_saturation":       true,
	"blood_oxygen_saturation": true,
	"respiratory_rate":        true,
	"wrist_temperature":       true,
}

// retiredSuspectMetrics were swept before stage 3 and are no longer.
var retiredSuspectMetrics = map[string]bool{
	"vo2_max":   true,
	"body_mass": true,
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
