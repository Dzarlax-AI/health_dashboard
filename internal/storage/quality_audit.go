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
		if err := s.commitBriefingWrite(ctx, tx); err != nil {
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
// runDate (tenant-local YYYY-MM-DD). It re-evaluates the whole window
// runDate-days .. runDate from scratch with suspectPointsSQL: the window's
// suspect flags are returned to ok, then its dates are evaluated in ascending
// order, so a point can move ok -> suspect or suspect -> ok. impossible flags
// are never touched; flags before the window stay as they are.
//
// Ordering rule: a date's verdicts depend only on its own points and the
// ok/suspect state of earlier dates. Every date is last evaluated by the run
// whose window ends `days` later, after all earlier dates are final, so
// consecutive nightly runs over nominal dates R1..Rn flag exactly what one
// ReplaySuspectPoints over R1-days .. Rn flags, also when points arrive late,
// as long as they arrive within the window of a later run. Corrections that
// arrive later than that need cmd/suspect_reeval (ReevaluateSuspectFlags).
//
// It returns the newly flagged points per metric. `sigma` is the robust z
// threshold and defaults to SuspectSigma if non-positive. `days` defaults to 7.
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

// ReplaySuspectPoints re-evaluates the local dates from..to (inclusive) from
// scratch in ascending order, as one nightly window spanning the range.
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
		flagged, unflagged, err := reevaluateSuspectWindowTx(ctx, tx, "metric_points", name, from, to, sigma)
		if err != nil {
			_ = tx.Rollback(ctx)
			s.cacheMu.Unlock()
			return out, fmt.Errorf("mark suspect %s: %w", name, err)
		}
		metricDates, projectionDates, err := s.recordSuspectRowsTx(ctx, tx, state, name, flagged, unflagged)
		if err != nil {
			_ = tx.Rollback(ctx)
			s.cacheMu.Unlock()
			return out, fmt.Errorf("record quality change for %s: %w", name, err)
		}
		if err := s.commitBriefingWrite(ctx, tx); err != nil {
			s.cacheMu.Unlock()
			return out, fmt.Errorf("commit mark suspect %s: %w", name, err)
		}
		s.cacheMu.Unlock()
		if len(unflagged) > 0 {
			log.Printf("[QUALITY] suspect sweep %s..%s returned %d %s points to ok", from, to, len(unflagged), name)
		}
		for _, date := range metricDates {
			affected[date] = struct{}{}
		}
		if len(metricDates) > 0 {
			affectedMetrics[name] = projectionDates
		}
		if len(flagged) > 0 {
			out[name] = len(flagged)
		}
	}
	if err := s.finalizeQualityChanges(ctx, affected, affectedMetrics); err != nil {
		return out, err
	}
	return out, nil
}

// reevaluateSuspectWindowTx returns the suspect flags of metric on the local
// dates from..to to ok, replays those dates in ascending order and reports
// the net change: points that became suspect and points that became ok.
// Points flagged before and after are in neither list.
func reevaluateSuspectWindowTx(ctx context.Context, tx pgx.Tx, table, metric, from, to string, sigma float64) (flagged, unflagged []suspectRow, err error) {
	rows, err := tx.Query(ctx, `UPDATE `+table+` SET quality='ok'
		 WHERE metric_name=$1 AND quality='suspect'
		   AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3
		RETURNING id, SUBSTRING(date,1,10), COALESCE(qty > 0, false)`, metric, from, to)
	if err != nil {
		return nil, nil, err
	}
	reset, err := scanSuspectRows(rows)
	if err != nil {
		return nil, nil, err
	}
	dates, err := suspectCandidateDates(ctx, tx, table, metric, from, to)
	if err != nil {
		return nil, nil, err
	}
	replayed, err := markSuspectDatesTx(ctx, tx, table, metric, dates, sigma, "")
	if err != nil {
		return nil, nil, err
	}
	was := make(map[int64]bool, len(reset))
	for _, r := range reset {
		was[r.id] = true
	}
	is := make(map[int64]bool, len(replayed))
	for _, r := range replayed {
		is[r.id] = true
		if !was[r.id] {
			flagged = append(flagged, r)
		}
	}
	for _, r := range reset {
		if !is[r.id] {
			unflagged = append(unflagged, r)
		}
	}
	return flagged, unflagged, nil
}

// suspectRow is a point whose quality a suspect check changed.
type suspectRow struct {
	id       int64
	date     string
	positive bool
}

func scanSuspectRows(rows pgx.Rows) ([]suspectRow, error) {
	defer rows.Close()
	var out []suspectRow
	for rows.Next() {
		var r suspectRow
		if err := rows.Scan(&r.id, &r.date, &r.positive); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// recordSuspectRowsTx journals a suspect change of one metric in the
// caller's transaction: every affected date is dirty, points that became
// suspect withdraw their positive daily cells, and positive HRV changes in
// either direction queue an HRV repair. It returns the affected dates and the
// dates whose metric caches must be cleared (HRV: only its repair dates).
func (s *DB) recordSuspectRowsTx(ctx context.Context, tx pgx.Tx, state CacheMaintenanceState, metric string, flagged, unflagged []suspectRow) ([]string, []string, error) {
	if len(flagged) == 0 && len(unflagged) == 0 {
		return nil, nil, nil
	}
	dirty := map[string]struct{}{}
	withdrawn := map[string]struct{}{}
	positive := map[string]struct{}{}
	for _, r := range flagged {
		dirty[r.date] = struct{}{}
		if r.positive {
			withdrawn[r.date] = struct{}{}
			positive[r.date] = struct{}{}
		}
	}
	for _, r := range unflagged {
		dirty[r.date] = struct{}{}
		if r.positive {
			positive[r.date] = struct{}{}
		}
	}
	dates := uniqueSortedDates(cacheDateSetKeys(dirty))
	var hrvDates []string
	if metric == "heart_rate_variability" {
		hrvDates = uniqueSortedDates(cacheDateSetKeys(positive))
	}
	withdrawals := withdrawalCells(metric, uniqueSortedDates(cacheDateSetKeys(withdrawn)))
	if err := s.recordCacheDirtyWithHRVRepairsTx(ctx, tx, state, dates, hrvDates, withdrawals); err != nil {
		return nil, nil, err
	}
	if metric == "heart_rate_variability" {
		return dates, hrvDates, nil
	}
	return dates, dates, nil
}

// SuspectSweepDays and SuspectSigma are the parameters of the nightly
// suspect sweep. The ingest-time check uses the same window and threshold, so
// it flags only what the next nightly sweep would flag.
// SuspectSigma is a robust z threshold: the distance of ln(qty) from the
// baseline median in units of the robust spread (1.4826 x MAD of ln(qty),
// floored per metric by suspectScaleFloor).
// SuspectBaselineDays is the trailing baseline window before a point's own
// date. SuspectMinBaselineDates is the fewest distinct dates with ok points
// of the same source that a baseline needs before it may flag anything, so a
// new device is not judged against two or three of its own first values.
const (
	SuspectSweepDays        = 7
	SuspectSigma            = 5.0
	SuspectBaselineDays     = 30
	SuspectMinBaselineDates = 7
)

// suspectScaleFloor is the smallest robust spread, in ln units (roughly a
// relative deviation: 0.05 = 5 %), a baseline may have. It keeps a narrow or
// quantised baseline (SpO2 readings of 96-98 %, one resting HR value a day)
// from flagging ordinary readings: with SuspectSigma = 5 a point needs to be
// at least exp(5 x floor) times the median (or that fraction of it) to be
// suspect. Values were chosen on the owner's full history (see
// docs/CALCULATION_UPDATES.md, stage 3 rule fix).
var suspectScaleFloor = map[string]float64{
	"heart_rate_variability":  0.05, // ×/÷ 1.28; real HRV spread is far wider, so it rarely binds
	"resting_heart_rate":      0.08, // ×/÷ 1.49; one value a day, real day-to-day changes
	"oxygen_saturation":       0.05, // ×/÷ 1.28; 97 % median -> suspect below ~75 %, so real desaturations stay ok
	"blood_oxygen_saturation": 0.05,
	"respiratory_rate":        0.08, // ×/÷ 1.49; 15/min median -> suspect above ~22, so an illness rise stays ok
}

// suspectPointsSQL is the one robust outlier check shared by the nightly
// sweep, the ingest-time check and the re-evaluation replay. For metric $1 it
// flags the ok points of table (alias mp) with a positive quantity on the
// local date $2 whose robust z exceeds $4:
//
//	|ln(qty) - median| / GREATEST(1.4826 * MAD, $6) > $4
//
// where median and MAD (median absolute deviation from that median) are taken
// over ln(qty) of the individual baseline points. The log scale makes the
// right-skewed HRV distribution symmetric and turns the floor $6
// (suspectScaleFloor) into a relative spread; median and MAD are not moved by
// the outliers they are meant to find, so normal night readings in the upper
// tail stay ok. The baseline is leave-date-out and per source: ok points with
// a positive quantity, of the same metric and the same source, on the local
// dates $3 .. $2-1 (the SuspectBaselineDays before the point's date).
// Excluding the whole date, not only the point, keeps the verdict independent
// of the order in which same-day points arrive and stops a same-day cluster of
// outliers from shifting its own baseline. A baseline needs at least $5
// distinct dates. scope may narrow the flagged rows with further parameters
// from $7 on. It returns each flagged row's id, local date and whether its
// quantity was positive.
func suspectPointsSQL(table, scope string) string {
	return `
			WITH base AS (
				SELECT source,
				       SUBSTRING(date,1,10) AS day,
				       LN(qty)              AS x
				  FROM ` + table + `
				 WHERE metric_name = $1
				   AND quality    = 'ok'
				   AND qty > 0
				   AND qty < 'Infinity'::real
				   AND SUBSTRING(date,1,10) >= $3
				   AND SUBSTRING(date,1,10) <  $2
			), centre AS (
				SELECT source,
				       PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY x) AS med,
				       COUNT(DISTINCT day) AS days
				  FROM base
				 GROUP BY source
				HAVING COUNT(DISTINCT day) >= $5
			), baseline AS (
				SELECT c.source, c.med, c.days,
				       1.4826 * PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY ABS(b.x - c.med)) AS scale
				  FROM base b
				  JOIN centre c ON b.source IS NOT DISTINCT FROM c.source
				 GROUP BY c.source, c.med, c.days
			)
			UPDATE ` + table + ` mp
			   SET quality = 'suspect'
			  FROM baseline b
			 WHERE mp.metric_name = $1
			   AND mp.quality     = 'ok'
			   AND mp.qty > 0
			   AND mp.qty < 'Infinity'::real
			   AND SUBSTRING(mp.date,1,10) = $2
			   AND mp.source IS NOT DISTINCT FROM b.source
			   AND b.days >= $5
			   AND ABS(CASE WHEN mp.qty > 0 AND mp.qty < 'Infinity'::real THEN LN(mp.qty) END - b.med)
			       / GREATEST(b.scale, $6::float8) > $4` + scope + `
			RETURNING mp.id, SUBSTRING(mp.date,1,10), COALESCE(mp.qty > 0, false)`
}

// suspectBaselineFrom is the first local date of the baseline of date day.
func suspectBaselineFrom(day string) (string, error) {
	d, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return "", err
	}
	return d.AddDate(0, 0, -SuspectBaselineDays).Format(time.DateOnly), nil
}

// suspectCandidateDates lists the local dates from..to that hold ok points
// with a quantity of metric, ascending.
func suspectCandidateDates(ctx context.Context, tx pgx.Tx, table, metric, from, to string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT SUBSTRING(date,1,10) AS day FROM `+table+`
		 WHERE metric_name=$1 AND quality='ok' AND qty IS NOT NULL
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
// returns the points it flagged.
func markSuspectDatesTx(ctx context.Context, tx pgx.Tx, table, metric string, dates []string, sigma float64, scope string, scopeArgs ...any) ([]suspectRow, error) {
	floor, ok := suspectScaleFloor[metric]
	if !ok || !(floor > 0) {
		return nil, fmt.Errorf("suspect check %s: no scale floor", metric)
	}
	ordered := append([]string(nil), dates...)
	sort.Strings(ordered)
	var all []suspectRow
	for _, day := range ordered {
		from, err := suspectBaselineFrom(day)
		if err != nil {
			return nil, fmt.Errorf("suspect date %q: %w", day, err)
		}
		args := append([]any{metric, day, from, sigma, SuspectMinBaselineDates, floor}, scopeArgs...)
		rows, err := tx.Query(ctx, suspectPointsSQL(table, scope), args...)
		if err != nil {
			return nil, err
		}
		flagged, err := scanSuspectRows(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, flagged...)
	}
	return all, nil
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
	dirty := changes.dates
	if isSleepSegmentMetric(metric) {
		dirty = append(daysBefore(changes.dates), changes.dates...)
	}
	err = s.recordCacheDirtyWithHRVRepairsTx(ctx, tx, state, dirty, hrvDates, changes.withdrawals)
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
		// Add-only: the record's own points are judged against earlier dates;
		// later dates whose baseline this record changes are re-evaluated by
		// the next nightly sweep.
		flagged, err := markSuspectDatesTx(ctx, tx, "metric_points", metric, dates, SuspectSigma, `
			   AND mp.health_record_id = $7`, recordID)
		if err != nil {
			return dailyPointRepairs{}, fmt.Errorf("ingest suspect check %s: %w", metric, err)
		}
		if len(flagged) == 0 {
			continue
		}
		var flaggedDates, positiveDates []string
		for _, r := range flagged {
			flaggedDates = append(flaggedDates, r.date)
			if r.positive {
				positiveDates = append(positiveDates, r.date)
			}
		}
		positiveDates = uniqueSortedDates(positiveDates)
		log.Printf("[QUALITY] ingest record=%d flagged %d suspect %s points on %v", recordID, len(flagged), metric, uniqueSortedDates(flaggedDates))
		if metric == "heart_rate_variability" {
			repairs.hrvDates = append(repairs.hrvDates, positiveDates...)
		}
		if cells := withdrawalCells(metric, positiveDates); len(cells) != 0 {
			repairs.withdrawals = append(repairs.withdrawals, cells)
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
	err := s.clearQualityChangedCaches(ctx, dates, affectedMetrics)
	s.cacheMu.Unlock()
	if err != nil {
		return err
	}
	// Preserve the legacy best-effort immediate refresh behavior. Any failure
	// leaves the durable dirty dates in the journal for the cache coordinator.
	s.UpsertRecentCache(dates, true)
	return nil
}

// clearQualityChangedCaches drops every cached value a quality change may
// have made stale: AI blocks and backfilled Energy snapshots of the dates,
// and per metric its hourly/minute rows and daily_scores columns, so a date
// that lost its last contributing sample is not left with the old value. The
// caller holds cacheMu (runtime) or runs it on a transaction-bound DB.
func (s *DB) clearQualityChangedCaches(ctx context.Context, dates []string, affectedMetrics map[string][]string) error {
	if _, err := s.execBriefingWrite(ctx, `DELETE FROM ai_briefing_blocks WHERE date = ANY($1)`, dates); err != nil {
		return fmt.Errorf("invalidate AI blocks after quality change: %w", err)
	}
	if _, err := s.execBriefingWrite(ctx, `DELETE FROM energy_snapshots WHERE date = ANY($1) AND 'backfilled' = ANY(flags)`, dates); err != nil {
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
				return fmt.Errorf("clear hourly %s after quality change: %w", metric, err)
			}
		}
		if _, err := s.execBriefingWrite(ctx, `DELETE FROM minute_metrics WHERE metric_name=$1 AND SUBSTRING(minute,1,10)=ANY($2)`, metric, metricDates); err != nil {
			return fmt.Errorf("clear minute %s after quality change: %w", metric, err)
		}
		for _, column := range dailyColumns[metric] {
			if _, err := s.execBriefingWrite(ctx, "UPDATE daily_scores SET "+column+"=NULL WHERE date = ANY($1)", metricDates); err != nil {
				return fmt.Errorf("clear daily %s after quality change: %w", column, err)
			}
		}
	}
	return nil
}

func cacheDateSetKeys(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	return keys
}

// zScoreEligible lists metrics where the robust outlier sweep is meaningful
// (each needs a suspectScaleFloor). These
// are autonomic and physiological signals with a stable personal distribution.
// Behavioural metrics (steps, calories) have legitimately bimodal distributions
// (rest day vs active day) that confuse a z-score — they belong in a different
// quality check.
//
// body_mass and vo2_max are deliberately not eligible (stage 3, D-4). Neither
// is a nightly autonomic signal: weight is a few readings a week whose 30-day
// spread is small, so a real fast change or a different scale reads as an
// outlier, and
// VO2 max is a sparse device estimate that steps when the algorithm or device
// changes. wrist_temperature is not eligible either: it is an interval scale
// (a log ratio has no meaning there), and a fever night is exactly the reading
// a relative rule would hide while the week-shift alert needs it. All three
// keep the hard-impossible ranges in internal/health/quality.go.
// retiredSuspectMetrics lists them so ReevaluateSuspectFlags can return their
// old flags to ok.
var zScoreEligible = map[string]bool{
	"heart_rate_variability":  true,
	"resting_heart_rate":      true,
	"oxygen_saturation":       true,
	"blood_oxygen_saturation": true,
	"respiratory_rate":        true,
}

// retiredSuspectMetrics were swept before stage 3 and are no longer.
var retiredSuspectMetrics = map[string]bool{
	"vo2_max":           true,
	"body_mass":         true,
	"wrist_temperature": true,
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
