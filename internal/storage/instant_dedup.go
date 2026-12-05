package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// One-off removal of instant-equivalent metric_points renderings written
// before schema contract v26 (see metric_instant.go and docs/INSTANT_DEDUP.md).
//
// Apple Health export.xml renders every record with the export-time UTC
// offset, so importing exports from two DST seasons stored one sample under
// two text keys ("... 19:06:32 +0100" and "... 20:06:32 +0200"). v26 stops new
// copies; this tool collapses the existing ones.
//
// A duplicate group is every non-UTC rendering of one (metric_name,
// COALESCE(source,''), UTC instant), where the instant is metricInstantSQL, the
// expression behind idx_points_metric_instant. A group collapses only when it
// is exactly the v26 write-time identity: distinct texts, quality 'ok', a
// counted quantity, and equal units, REAL quantity and measurement grain
// (storedGrainSQL). Any other group is reported and never touched. UTC
// ("+0000") renderings are outside the scan: contract 6 aliases them at read
// time and v26 deliberately keeps them, so they are not duplicates here either.
//
// Survivor: the bytewise-first rendering (COLLATE "C"), the same row v26's
// resolver (earliestStoredDateSQL) treats as "stored" and aggregate contract 6
// counts for steps. An import that resolved its staged rows before this tool
// ran therefore targets the surviving key, step totals do not move, and the
// result is deterministic on every replay. When another copy carries a
// fresher XML snapshot, the survivor inherits that copy's receipt, import run
// and snapshot, exactly as a v26 promotion of the newer export would have
// refreshed the stored row. Source never changes: it is part of the group key.

const (
	instantDedupActionCollapse   = "collapse"
	instantDedupActionConflict   = "conflict"
	instantDedupActionIneligible = "ineligible"
)

// InstantDedupOptions selects the instants processed by DedupInstantRenderings.
type InstantDedupOptions struct {
	// From and To are inclusive UTC dates (YYYY-MM-DD) of the observation
	// instant. Empty values use the earliest/latest stored instant.
	From, To string
	// Metrics limits the scan; empty means every stored metric.
	Metrics []string
	// Apply deletes; otherwise the run is read-only.
	Apply bool
	// BatchDays is the UTC window processed per transaction (default 1).
	BatchDays int
	// LimitDays stops after this many windows that contained collapsible
	// groups (0 = no limit). The report names the window to resume from.
	LimitDays int
	// BackupTable, when set, receives every deleted row and the previous
	// state of every survivor whose metadata is refreshed, in the delete's
	// transaction. It is created in the tenant schema when missing.
	BackupTable string
	// SampleDays is the number of before/after daily totals per metric.
	SampleDays int
	// ExampleLimit caps reported example groups that are not collapsed.
	ExampleLimit int
	// Progress, when set, is called after each window that had groups.
	Progress func(InstantDedupWindow)
	// BatchTimeout bounds one window transaction (default 2 minutes).
	BatchTimeout time.Duration
}

// InstantDedupWindow describes one processed UTC window.
type InstantDedupWindow struct {
	From, To           string
	CollapseGroups     int64
	RowsDeleted        int64
	SurvivorsRefreshed int64
	SkippedGroups      int64
	DirtyDates         []string
	Elapsed            time.Duration
	Applied            bool
}

// InstantDedupYear holds per-year counts. Groups are counted on the
// survivor's local day, deleted rows on their own local day.
type InstantDedupYear struct {
	Groups      int64
	RowsDeleted int64
	QtyDeleted  float64
}

// InstantDedupMetric holds per-metric counts.
type InstantDedupMetric struct {
	Metric           string
	Groups           int64
	RowsDeleted      int64
	QtyDeleted       float64
	ConflictGroups   int64
	ConflictRows     int64
	IneligibleGroups int64
	IneligibleRows   int64
	Years            map[string]*InstantDedupYear
	// RangeSumBefore/After are raw SUM(qty) of quality='ok' rows whose
	// instant lies in the processed range (filled for metrics with deletions).
	RangeSumBefore, RangeSumAfter float64
	days                          map[string]*instantDedupDay
}

type instantDedupDay struct {
	rows int64
	qty  float64
}

// InstantDedupExample is one group that was not collapsed.
type InstantDedupExample struct {
	Metric, Source, Action string
	Instant                time.Time
	Rows                   []string
}

// InstantDedupSample compares raw daily totals of one metric/local day.
type InstantDedupSample struct {
	Metric, Day   string
	RowsDeleted   int64
	Before, After float64
}

// InstantDedupReport is the result of a run.
type InstantDedupReport struct {
	Apply              bool
	From, To           string
	Windows            int
	WindowsWithGroups  int
	WindowsApplied     int
	RowsDeleted        int64
	SurvivorsRefreshed int64
	DirtyDates         int
	Stopped            bool
	ResumeFrom         string
	Metrics            map[string]*InstantDedupMetric
	Examples           []InstantDedupExample
	Samples            []InstantDedupSample
	Elapsed            time.Duration
}

// SortedMetrics returns per-metric results ordered by name.
func (r *InstantDedupReport) SortedMetrics() []*InstantDedupMetric {
	out := make([]*InstantDedupMetric, 0, len(r.Metrics))
	for _, m := range r.Metrics {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Metric < out[j].Metric })
	return out
}

func (r *InstantDedupReport) metric(name string) *InstantDedupMetric {
	m := r.Metrics[name]
	if m == nil {
		m = &InstantDedupMetric{Metric: name, Years: map[string]*InstantDedupYear{}, days: map[string]*instantDedupDay{}}
		r.Metrics[name] = m
	}
	return m
}

func (m *InstantDedupMetric) year(day string) *InstantDedupYear {
	y := day
	if len(y) >= 4 {
		y = y[:4]
	}
	v := m.Years[y]
	if v == nil {
		v = &InstantDedupYear{}
		m.Years[y] = v
	}
	return v
}

// instantFreshnessSQL is the snapshot precedence XML promotion compares.
func instantFreshnessSQL(row string) string {
	return `COALESCE(` + row + `.source_snapshot_at, CASE WHEN ` + row + `.origin <> 'apple_health_xml' THEN ` + row + `.received_at END, '-infinity')`
}

// instantDedupPlanSQL classifies every row of one UTC window. Parameters:
// $1 metric names, $2/$3 the half-open UTC instant window. The window predicate
// is the indexed expression, so each metric is one idx_points_metric_instant
// range scan; grain is evaluated only for rows that share an instant.
func instantDedupPlanSQL() string {
	inst := metricInstantSQL("p.date")
	return `WITH pts AS MATERIALIZED (
		SELECT p.id, p.metric_name, p.source, COALESCE(p.source,'') AS src, p.date, p.units, p.qty, p.quality,
		       p.origin, p.health_record_id, p.import_run_id, p.source_snapshot_at, p.received_at,
		       ` + inst + ` AS instant
		  FROM metric_points p
		 WHERE p.metric_name = ANY($1::text[])
		   AND ` + inst + ` >= $2::timestamp AND ` + inst + ` < $3::timestamp
		   AND substring(p.date,22,4) <> '0000'
	), grouped AS MATERIALIZED (
		SELECT p.*, count(*) OVER (PARTITION BY metric_name, src, instant) AS group_rows FROM pts p
	), cand AS MATERIALIZED (
		SELECT g.*, ` + storedGrainSQL("g") + ` AS grain, ` + instantFreshnessSQL("g") + ` AS freshness,
		       count(*) OVER (PARTITION BY metric_name, src, date) > 1 AS same_text
		  FROM grouped g WHERE group_rows > 1
	), keyed AS MATERIALIZED (
		SELECT c.*, COALESCE(quality='ok' AND (qty>0 OR (qty=0 AND grain='hour_sum')), false) AS usable,
		       COALESCE('u:'||units,'-') || '|' || COALESCE(qty::real::text,'-') || '|' || grain AS value_key
		  FROM cand c
	), plan AS MATERIALIZED (
		-- Window aggregates instead of GROUP BY + join: CTE row estimates are
		-- unreliable and a misestimated join turns quadratic per window.
		SELECT k.*,
		       CASE WHEN bool_or(same_text) OVER w OR NOT bool_and(usable) OVER w
		            THEN '` + instantDedupActionIneligible + `'
		            WHEN min(value_key COLLATE "C") OVER w <> max(value_key COLLATE "C") OVER w
		            THEN '` + instantDedupActionConflict + `'
		            ELSE '` + instantDedupActionCollapse + `' END AS action,
		       first_value(id) OVER wh AS head_id,
		       first_value(id) OVER wh = id AS is_head,
		       first_value(id) OVER wf AS fresh_id,
		       first_value(freshness) OVER wf AS fresh_freshness,
		       first_value(health_record_id) OVER wf AS fresh_health_record_id,
		       first_value(import_run_id) OVER wf AS fresh_import_run_id,
		       first_value(source_snapshot_at) OVER wf AS fresh_source_snapshot_at,
		       first_value(origin) OVER wf AS fresh_origin,
		       first_value(received_at) OVER wf AS fresh_received_at
		  FROM keyed k
		WINDOW w AS (PARTITION BY metric_name, src, instant),
		       wh AS (w ORDER BY (date COLLATE "C" < '` + EarliestPlausibleHealthDate + `'), date COLLATE "C", id ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING),
		       wf AS (w ORDER BY freshness DESC, id DESC ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING)
	)`
}

// instantDedupSummarySQL aggregates the plan by metric, action, head flag and
// local day: [metric, action, is_head, day, rows, qty].
const instantDedupSummarySQL = `(SELECT COALESCE(jsonb_agg(jsonb_build_array(metric_name, action, is_head, day, n, q)), '[]'::jsonb) FROM (
		SELECT metric_name, action, is_head, substring(date,1,10) AS day, count(*) AS n, COALESCE(sum(qty),0)::float8 AS q
		  FROM plan GROUP BY metric_name, action, is_head, substring(date,1,10)) s)`

func instantDedupDryRunSQL() string {
	return instantDedupPlanSQL() + ` SELECT ` + instantDedupSummarySQL
}

func instantDedupExamplesSQL() string {
	return instantDedupPlanSQL() + `
		SELECT metric_name, src, action, instant,
		       array_agg(date || ' qty=' || COALESCE(qty::text,'NULL') || ' units=' || COALESCE(units,'NULL') ||
		                 ' grain=' || grain || ' quality=' || COALESCE(quality,'NULL') ORDER BY date COLLATE "C")
		  FROM plan WHERE action <> '` + instantDedupActionCollapse + `'
		 GROUP BY metric_name, src, action, instant
		 ORDER BY metric_name, instant LIMIT $4`
}

// instantDedupApplySQL deletes the non-surviving rows of collapsible groups,
// refreshes survivor metadata from a fresher copy, optionally backs both up,
// and returns what the existing repair path needs: dirty local days (deleted
// and surviving renderings, since an offset shift can cross midnight), HRV
// repair days, withdrawn step cells and aggregate withdrawals, built exactly as
// RemoveAutoExportForRange builds them for a deletion.
func instantDedupApplySQL(backupTable string) string {
	refreshWhere := `k.action='` + instantDedupActionCollapse + `' AND k.is_head AND k.fresh_id<>k.id AND k.fresh_freshness > k.freshness`
	backup := ""
	if backupTable != "" {
		backup = `, backup AS (
		INSERT INTO ` + backupTable + `
		SELECT mp.*, b.role, b.head_id, now() FROM metric_points mp JOIN (
			SELECT d.id, d.head_id, 'deleted'::text AS role FROM plan d
			 WHERE d.action='` + instantDedupActionCollapse + `' AND NOT d.is_head
			UNION ALL
			SELECT k.id, k.head_id, 'survivor_before' FROM plan k WHERE ` + refreshWhere + `
		) b ON b.id=mp.id
		RETURNING 1)`
	}
	return instantDedupPlanSQL() + backup + `, deleted AS (
		DELETE FROM metric_points mp USING plan d
		 WHERE mp.id=d.id AND d.action='` + instantDedupActionCollapse + `' AND NOT d.is_head
		RETURNING mp.metric_name, mp.date, mp.source, mp.qty, mp.quality, mp.origin, mp.health_record_id
	), refreshed AS (
		UPDATE metric_points s
		   SET health_record_id=k.fresh_health_record_id, import_run_id=k.fresh_import_run_id,
		       source_snapshot_at=k.fresh_source_snapshot_at, origin=k.fresh_origin, received_at=k.fresh_received_at
		  FROM plan k
		 WHERE s.id=k.id AND ` + refreshWhere + `
		RETURNING s.id
	), heads AS (
		SELECT metric_name, date, source, qty, quality, origin, health_record_id FROM plan
		 WHERE action='` + instantDedupActionCollapse + `' AND is_head
	), touched AS (
		SELECT * FROM deleted UNION ALL SELECT * FROM heads
	)
	SELECT ` + instantDedupSummarySQL + `,
	       (SELECT count(*) FROM deleted),
	       (SELECT count(*) FROM refreshed),
	       ARRAY(SELECT DISTINCT substring(date,1,10) FROM touched ORDER BY 1),
	       ARRAY(SELECT DISTINCT substring(d.date,1,10) FROM deleted d
	              WHERE d.metric_name='heart_rate_variability' AND d.quality='ok' AND d.qty>0 ORDER BY 1),
	       (SELECT jsonb_agg(DISTINCT jsonb_build_array(substring(t.date,1,16), COALESCE(t.source,'')))
	          FROM touched t WHERE ` + usableStepPointSQL("t") + `),
	       (SELECT jsonb_agg(DISTINCT jsonb_build_array(substring(d.date,1,10), d.metric_name))
	          FROM deleted d WHERE d.quality='ok' AND d.qty>0 AND d.metric_name IN ` + hdbtDailyWithdrawalMetrics + `),
	       (SELECT jsonb_agg(DISTINCT jsonb_build_array(d.metric_name, substring(d.date,1,10), substring(d.date,1,13), COALESCE(d.source,'')))
	          FROM deleted d WHERE d.metric_name NOT IN ` + storedStepsSQL + ` AND d.metric_name <> 'heart_rate_variability')`
}

// instantDedupDailyColumns maps metrics to the daily_scores column the
// ordinary daily writer retains with COALESCE when every input vanished.
// Steps (repairWithdrawnSteps) and HRV (durable HRV repair) have their own
// withdrawal paths; the sleep block keeps its own retention rules.
var instantDedupDailyColumns = map[string]string{
	"active_energy":           "calories",
	"apple_exercise_time":     "exercise_min",
	"resting_heart_rate":      "rhr_avg",
	"blood_oxygen_saturation": "spo2_avg",
	"oxygen_saturation":       "spo2_avg",
	"vo2_max":                 "vo2_avg",
	"respiratory_rate":        "resp_avg",
}

// clearInstantDedupCells removes cached hours, minutes and daily values that
// only deleted renderings supported. The aggregate writers upsert the
// (hour, source) cells that still have points and never remove a cell whose
// points disappeared ("an absent hour does not prove withdrawal"), so a
// deletion must clear those cells itself, as the quality sweep does. Only
// cells with no remaining usable point are touched, so readers never see a
// value lower than the de-duplicated one while the dirty dates wait for
// their rebuild. cells: [metric, day, YYYY-MM-DD HH, source].
func clearInstantDedupCells(ctx context.Context, tx pgx.Tx, cells []byte) error {
	if len(cells) == 0 {
		return nil
	}
	const cte = `WITH cells AS (
		SELECT DISTINCT e->>0 AS metric, e->>1 AS day, e->>2 AS hour, e->>3 AS source
		  FROM jsonb_array_elements($1::jsonb) e)`
	const remainsInHour = `EXISTS (SELECT FROM metric_points p WHERE p.metric_name=c.metric
		AND substring(p.date,1,10)=c.day AND substring(p.date,1,13)=c.hour AND COALESCE(p.source,'')=c.source
		AND p.quality='ok' AND p.qty>0)`
	hourly, err := tx.Exec(ctx, cte+` DELETE FROM hourly_metrics h USING cells c
		WHERE h.metric_name=c.metric AND h.hour=c.hour||':00' AND h.source=c.source AND NOT `+remainsInHour, json.RawMessage(cells))
	if err != nil {
		return fmt.Errorf("clear withdrawn hours: %w", err)
	}
	if _, err := tx.Exec(ctx, cte+` DELETE FROM minute_metrics m USING cells c
		WHERE m.metric_name=c.metric AND substring(m.minute,1,13)=c.hour AND m.source=c.source AND NOT `+remainsInHour, json.RawMessage(cells)); err != nil {
		return fmt.Errorf("clear withdrawn minutes: %w", err)
	}
	var days [][2]string
	rows, err := tx.Query(ctx, cte+` SELECT DISTINCT c.metric, c.day FROM cells c
		WHERE c.metric = ANY($2) AND NOT EXISTS (SELECT FROM metric_points p WHERE p.metric_name=c.metric
		  AND substring(p.date,1,10)=c.day AND p.quality='ok' AND p.qty>0)`, json.RawMessage(cells), instantDedupDailyMetricNames())
	if err != nil {
		return fmt.Errorf("find emptied days: %w", err)
	}
	for rows.Next() {
		var d [2]string
		if err := rows.Scan(&d[0], &d[1]); err != nil {
			rows.Close()
			return err
		}
		days = append(days, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, d := range days {
		if _, err := tx.Exec(ctx, `UPDATE daily_scores SET `+instantDedupDailyColumns[d[0]]+`=NULL WHERE date=$1`, d[1]); err != nil {
			return fmt.Errorf("clear emptied daily %s %s: %w", d[0], d[1], err)
		}
	}
	// The sleep block (live_daily / legacy_daily_sleep, DailyRetainedSleepSQL)
	// keeps every prior sleep_* field when the rebuilt sleep_total is NULL, so
	// a local day whose last sleep input was a deleted rendering would keep the
	// duplicate's night forever. Invalidate that day's block only when no
	// sleep input of any metric or source remains; days that still have input
	// keep the normal incomplete-source retention. The dbt worker converges
	// through the hdbt_daily_withdrawals rows recorded for the same deletes.
	sleepTag, err := tx.Exec(ctx, cte+` UPDATE daily_scores d
		SET sleep_total=NULL, sleep_deep=NULL, sleep_rem=NULL, sleep_core=NULL, sleep_awake=NULL, sleep_unspecified=NULL
		WHERE d.date IN (SELECT DISTINCT c.day FROM cells c WHERE c.metric = ANY($2))
		  AND NOT EXISTS (SELECT FROM metric_points p WHERE p.metric_name = ANY($2)
		      AND substring(p.date,1,10)=d.date AND p.quality='ok' AND p.qty>0)`,
		json.RawMessage(cells), sleepMetricNames)
	if err != nil {
		return fmt.Errorf("clear emptied sleep blocks: %w", err)
	}
	if hourly.RowsAffected() > 0 || len(days) > 0 || sleepTag.RowsAffected() > 0 {
		return MarkMetricCatalogHoursChangedTx(ctx, tx)
	}
	return nil
}

func instantDedupDailyMetricNames() []string {
	out := make([]string, 0, len(instantDedupDailyColumns))
	for m := range instantDedupDailyColumns {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

type instantDedupSummaryRow struct {
	metric, action, day string
	head                bool
	rows                int64
	qty                 float64
}

func decodeInstantDedupSummary(raw []byte) ([]instantDedupSummaryRow, error) {
	var cells [][]json.RawMessage
	if err := json.Unmarshal(raw, &cells); err != nil {
		return nil, fmt.Errorf("decode dedup summary: %w", err)
	}
	out := make([]instantDedupSummaryRow, 0, len(cells))
	for _, c := range cells {
		if len(c) != 6 {
			return nil, fmt.Errorf("decode dedup summary: row has %d cells", len(c))
		}
		var r instantDedupSummaryRow
		for i, dst := range []any{&r.metric, &r.action, &r.head, &r.day, &r.rows, &r.qty} {
			if err := json.Unmarshal(c[i], dst); err != nil {
				return nil, fmt.Errorf("decode dedup summary: %w", err)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// window statistics derived from a summary.
type instantDedupWindowStats struct {
	collapseGroups, deleteRows, skippedGroups int64
}

func summarizeInstantDedup(rows []instantDedupSummaryRow) instantDedupWindowStats {
	var s instantDedupWindowStats
	for _, r := range rows {
		switch {
		case r.action == instantDedupActionCollapse && r.head:
			s.collapseGroups += r.rows
		case r.action == instantDedupActionCollapse:
			s.deleteRows += r.rows
		case r.head:
			s.skippedGroups += r.rows
		}
	}
	return s
}

func (r *InstantDedupReport) add(rows []instantDedupSummaryRow) {
	for _, row := range rows {
		m := r.metric(row.metric)
		switch row.action {
		case instantDedupActionCollapse:
			if row.head {
				m.Groups += row.rows
				m.year(row.day).Groups += row.rows
				continue
			}
			m.RowsDeleted += row.rows
			m.QtyDeleted += row.qty
			y := m.year(row.day)
			y.RowsDeleted += row.rows
			y.QtyDeleted += row.qty
			d := m.days[row.day]
			if d == nil {
				d = &instantDedupDay{}
				m.days[row.day] = d
			}
			d.rows += row.rows
			d.qty += row.qty
		case instantDedupActionConflict:
			m.ConflictRows += row.rows
			if row.head {
				m.ConflictGroups += row.rows
			}
		default:
			m.IneligibleRows += row.rows
			if row.head {
				m.IneligibleGroups += row.rows
			}
		}
	}
}

// DedupInstantRenderings runs the dry-run or apply described above.
func (s *DB) DedupInstantRenderings(ctx context.Context, opts InstantDedupOptions) (*InstantDedupReport, error) {
	started := time.Now()
	if opts.BatchDays <= 0 {
		opts.BatchDays = 1
	}
	if opts.SampleDays < 0 {
		opts.SampleDays = 0
	}
	if opts.ExampleLimit < 0 {
		opts.ExampleLimit = 0
	}
	if opts.BatchTimeout <= 0 {
		opts.BatchTimeout = 2 * time.Minute
	}
	backup := ""
	if opts.BackupTable != "" {
		if !opts.Apply {
			return nil, errors.New("a backup table is only used with apply")
		}
		backup = pgx.Identifier{opts.BackupTable}.Sanitize()
	}
	metrics, err := s.instantDedupMetrics(ctx, opts.Metrics)
	if err != nil {
		return nil, err
	}
	report := &InstantDedupReport{Apply: opts.Apply, Metrics: map[string]*InstantDedupMetric{}}
	if len(metrics) == 0 {
		report.Elapsed = time.Since(started)
		return report, nil
	}
	from, to, empty, err := s.instantDedupRange(ctx, metrics, opts.From, opts.To)
	if err != nil {
		return nil, err
	}
	if empty {
		report.Elapsed = time.Since(started)
		return report, nil
	}
	report.From, report.To = from.Format(time.DateOnly), to.AddDate(0, 0, -1).Format(time.DateOnly)
	if opts.Apply {
		release, err := s.holdImportDedupLock(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	if backup != "" {
		if err := s.ensureInstantDedupBackup(ctx, backup); err != nil {
			return nil, err
		}
	}
	dirty := map[string]bool{}
	for start := from; start.Before(to); {
		end := start.AddDate(0, 0, opts.BatchDays)
		if end.After(to) {
			end = to
		}
		if opts.LimitDays > 0 && report.WindowsWithGroups >= opts.LimitDays {
			report.Stopped = true
			report.ResumeFrom = start.Format(time.DateOnly)
			break
		}
		window, err := s.instantDedupWindow(ctx, opts, backup, metrics, start, end, report)
		if err != nil {
			return report, fmt.Errorf("window %s..%s: %w", start.Format(time.DateOnly), end.Format(time.DateOnly), err)
		}
		report.Windows++
		if window.CollapseGroups > 0 || window.SkippedGroups > 0 {
			if window.CollapseGroups > 0 {
				report.WindowsWithGroups++
			}
			if window.Applied {
				report.WindowsApplied++
			}
			for _, d := range window.DirtyDates {
				dirty[d] = true
			}
			if opts.Progress != nil {
				opts.Progress(window)
			}
		}
		start = end
	}
	report.DirtyDates = len(dirty)
	if err := s.instantDedupTotals(ctx, opts, metrics, from, to, report); err != nil {
		return report, err
	}
	report.Elapsed = time.Since(started)
	return report, nil
}

func (s *DB) instantDedupWindow(ctx context.Context, opts InstantDedupOptions, backup string, metrics []string, start, end time.Time, report *InstantDedupReport) (InstantDedupWindow, error) {
	t0 := time.Now()
	window := InstantDedupWindow{From: start.Format(time.DateOnly), To: end.AddDate(0, 0, -1).Format(time.DateOnly)}
	wctx, cancel := context.WithTimeout(ctx, opts.BatchTimeout)
	defer cancel()

	// Read-only probe: windows without groups never take the journal lock.
	var raw []byte
	err := pgx.BeginTxFunc(wctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return tx.QueryRow(wctx, instantDedupDryRunSQL(), metrics, start, end).Scan(&raw)
	})
	if err != nil {
		return window, fmt.Errorf("plan: %w", err)
	}
	probe, err := decodeInstantDedupSummary(raw)
	if err != nil {
		return window, err
	}
	stats := summarizeInstantDedup(probe)
	window.SkippedGroups = stats.skippedGroups
	if stats.skippedGroups > 0 && len(report.Examples) < opts.ExampleLimit {
		if err := s.instantDedupExamples(wctx, metrics, start, end, opts.ExampleLimit-len(report.Examples), report); err != nil {
			return window, err
		}
	}
	if !opts.Apply || stats.collapseGroups == 0 {
		report.add(probe)
		window.CollapseGroups, window.RowsDeleted = stats.collapseGroups, stats.deleteRows
		window.Elapsed = time.Since(t0)
		return window, nil
	}

	applied, err := s.applyInstantDedupWindow(wctx, backup, metrics, start, end)
	if err != nil {
		return window, err
	}
	report.add(applied.summary)
	astats := summarizeInstantDedup(applied.summary)
	if applied.deleted != astats.deleteRows {
		return window, fmt.Errorf("deleted %d rows, plan had %d", applied.deleted, astats.deleteRows)
	}
	window.Applied = true
	window.CollapseGroups, window.RowsDeleted = astats.collapseGroups, applied.deleted
	window.SkippedGroups = astats.skippedGroups
	window.SurvivorsRefreshed = applied.refreshed
	window.DirtyDates = applied.dirty
	report.RowsDeleted += applied.deleted
	report.SurvivorsRefreshed += applied.refreshed
	window.Elapsed = time.Since(t0)
	return window, nil
}

type instantDedupApplied struct {
	summary            []instantDedupSummaryRow
	deleted, refreshed int64
	dirty              []string
}

// applyInstantDedupWindow is one bounded transaction. It takes the cache
// maintenance journal row lock first: live ingest, XML promotion, Auto Export
// removal, the quality sweep and cache maintenance all serialize on that lock
// before touching metric_points (there is no tenant advisory lock for
// imports). The dirty generations, HRV repair markers, aggregate withdrawals
// and step-cell repair commit with the delete.
func (s *DB) applyInstantDedupWindow(ctx context.Context, backup string, metrics []string, start, end time.Time) (instantDedupApplied, error) {
	var out instantDedupApplied
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	state, err := lockCacheMaintenanceRow(ctx, tx)
	if err != nil {
		return out, err
	}
	// The run holds the import exclusion lock, so no lease can start; this
	// re-check only guards against a lease that predates the run.
	if err := refuseRunningImportLease(ctx, tx); err != nil {
		return out, err
	}
	var raw, stepCells, withdrawals, cells []byte
	var hrvDates []string
	if err := tx.QueryRow(ctx, instantDedupApplySQL(backup), metrics, start, end).Scan(
		&raw, &out.deleted, &out.refreshed, &out.dirty, &hrvDates, &stepCells, &withdrawals, &cells); err != nil {
		return out, fmt.Errorf("delete duplicate renderings: %w", err)
	}
	if out.summary, err = decodeInstantDedupSummary(raw); err != nil {
		return out, err
	}
	if out.deleted == 0 {
		return out, nil
	}
	if err := clearInstantDedupCells(ctx, tx, cells); err != nil {
		return out, err
	}
	if err := repairWithdrawnSteps(ctx, tx, stepCells); err != nil {
		return out, err
	}
	if err := s.recordCacheDirtyWithHRVRepairsTx(ctx, tx, state, out.dirty, hrvDates, withdrawals); err != nil {
		return out, fmt.Errorf("mark dirty dates: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return out, err
	}
	return out, nil
}

func (s *DB) instantDedupExamples(ctx context.Context, metrics []string, start, end time.Time, limit int, report *InstantDedupReport) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, instantDedupExamplesSQL(), metrics, start, end, limit)
		if err != nil {
			return fmt.Errorf("examples: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var e InstantDedupExample
			if err := rows.Scan(&e.Metric, &e.Source, &e.Action, &e.Instant, &e.Rows); err != nil {
				return err
			}
			report.Examples = append(report.Examples, e)
		}
		return rows.Err()
	})
}

// instantDedupMetrics returns the requested metrics or every stored metric
// name via a loose index scan of the (metric_name, date, source) key.
func (s *DB) instantDedupMetrics(ctx context.Context, requested []string) ([]string, error) {
	if len(requested) > 0 {
		out := append([]string(nil), requested...)
		sort.Strings(out)
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `WITH RECURSIVE m AS (
		(SELECT metric_name FROM metric_points ORDER BY metric_name LIMIT 1)
		UNION ALL
		SELECT (SELECT p.metric_name FROM metric_points p WHERE p.metric_name > m.metric_name ORDER BY p.metric_name LIMIT 1)
		  FROM m WHERE m.metric_name IS NOT NULL
	) SELECT metric_name FROM m WHERE metric_name IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("list metrics: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// instantDedupRange returns the half-open UTC range [from, to).
func (s *DB) instantDedupRange(ctx context.Context, metrics []string, fromValue, toValue string) (time.Time, time.Time, bool, error) {
	var from, to time.Time
	if fromValue != "" {
		t, err := time.Parse(time.DateOnly, fromValue)
		if err != nil {
			return from, to, false, fmt.Errorf("parse from: %w", err)
		}
		from = t
	}
	if toValue != "" {
		t, err := time.Parse(time.DateOnly, toValue)
		if err != nil {
			return from, to, false, fmt.Errorf("parse to: %w", err)
		}
		to = t.AddDate(0, 0, 1)
	}
	if fromValue == "" || toValue == "" {
		inst := metricInstantSQL("date")
		for _, m := range metrics {
			for _, dir := range []string{"ASC", "DESC"} {
				var at *time.Time
				err := s.pool.QueryRow(ctx, `SELECT `+inst+` FROM metric_points WHERE metric_name=$1 AND `+inst+
					` IS NOT NULL ORDER BY `+inst+` `+dir+` LIMIT 1`, m).Scan(&at)
				if errors.Is(err, pgx.ErrNoRows) {
					break
				}
				if err != nil {
					return from, to, false, fmt.Errorf("instant range of %s: %w", m, err)
				}
				day := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
				if dir == "ASC" && fromValue == "" && (from.IsZero() || day.Before(from)) {
					from = day
				}
				if dir == "DESC" && toValue == "" && (to.IsZero() || !day.Before(to)) {
					to = day.AddDate(0, 0, 1)
				}
			}
		}
	}
	if from.IsZero() || to.IsZero() || !from.Before(to) {
		if fromValue != "" && toValue != "" && !from.Before(to) {
			return from, to, false, errors.New("from is after to")
		}
		return from, to, true, nil
	}
	return from, to, false, nil
}

func (s *DB) ensureInstantDedupBackup(ctx context.Context, table string) error {
	_, err := s.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+table+` (LIKE metric_points);
		ALTER TABLE `+table+` ADD COLUMN IF NOT EXISTS dedup_role TEXT,
			ADD COLUMN IF NOT EXISTS dedup_survivor_id BIGINT,
			ADD COLUMN IF NOT EXISTS deduped_at TIMESTAMPTZ`)
	if err != nil {
		return fmt.Errorf("create backup table: %w", err)
	}
	return nil
}

// instantDedupTotals fills raw range sums and sample days for metrics that
// lost rows. Dry-run reads "before" from the database; apply reads "after".
func (s *DB) instantDedupTotals(ctx context.Context, opts InstantDedupOptions, metrics []string, from, to time.Time, report *InstantDedupReport) error {
	inst := metricInstantSQL("date")
	for _, name := range metrics {
		m := report.Metrics[name]
		if m == nil || m.RowsDeleted == 0 {
			continue
		}
		var current float64
		if err := s.pool.QueryRow(ctx, `SELECT COALESCE(sum(qty),0)::float8 FROM metric_points
			WHERE metric_name=$1 AND `+inst+` >= $2::timestamp AND `+inst+` < $3::timestamp AND quality='ok'`,
			name, from, to).Scan(&current); err != nil {
			return fmt.Errorf("range total of %s: %w", name, err)
		}
		m.RangeSumBefore, m.RangeSumAfter = instantBeforeAfter(opts.Apply, current, m.QtyDeleted)
		if opts.SampleDays == 0 {
			continue
		}
		days := make([]string, 0, len(m.days))
		for d := range m.days {
			days = append(days, d)
		}
		sort.Slice(days, func(i, j int) bool {
			a, b := m.days[days[i]], m.days[days[j]]
			if a.qty != b.qty {
				return a.qty > b.qty
			}
			return days[i] < days[j]
		})
		if len(days) > opts.SampleDays {
			days = days[:opts.SampleDays]
		}
		sort.Strings(days)
		for _, day := range days {
			next, err := addDay(day)
			if err != nil {
				return err
			}
			var total float64
			// The key range serves the unique (metric_name, date, source)
			// index; the substring keeps the day exact under any collation.
			if err := s.pool.QueryRow(ctx, `SELECT COALESCE(sum(qty),0)::float8 FROM metric_points
				WHERE metric_name=$1 AND date >= $2 AND date < $3 AND substring(date,1,10)=$2 AND quality='ok'`,
				name, day, next).Scan(&total); err != nil {
				return fmt.Errorf("daily total of %s %s: %w", name, day, err)
			}
			before, after := instantBeforeAfter(opts.Apply, total, m.days[day].qty)
			report.Samples = append(report.Samples, InstantDedupSample{Metric: name, Day: day, RowsDeleted: m.days[day].rows, Before: before, After: after})
		}
	}
	return nil
}

func instantBeforeAfter(applied bool, current, deleted float64) (float64, float64) {
	if applied {
		return current + deleted, current
	}
	return current, current - deleted
}

// FormatInstantDedupReport renders a plain-text operator summary.
func FormatInstantDedupReport(r *InstantDedupReport) string {
	var b strings.Builder
	mode := "DRY-RUN (no writes)"
	if r.Apply {
		mode = "APPLY"
	}
	fmt.Fprintf(&b, "instant dedup %s  range(UTC instant)=%s..%s  windows=%d with_groups=%d applied=%d  elapsed=%s\n",
		mode, r.From, r.To, r.Windows, r.WindowsWithGroups, r.WindowsApplied, r.Elapsed.Round(time.Millisecond))
	var groups, rows, skipped int64
	for _, m := range r.SortedMetrics() {
		groups += m.Groups
		rows += m.RowsDeleted
		skipped += m.ConflictGroups + m.IneligibleGroups
	}
	verb := "would delete"
	if r.Apply {
		verb = "deleted"
	}
	fmt.Fprintf(&b, "total: groups=%d rows %s=%d skipped_groups=%d", groups, verb, rows, skipped)
	if r.Apply {
		fmt.Fprintf(&b, " survivors_refreshed=%d dirty_dates=%d", r.SurvivorsRefreshed, r.DirtyDates)
	}
	b.WriteString("\n")
	if r.Stopped {
		fmt.Fprintf(&b, "stopped by --limit-days; resume with --from %s\n", r.ResumeFrom)
	}
	b.WriteString("\nper metric:\n")
	fmt.Fprintf(&b, "  %-32s %10s %10s %14s %16s %16s %8s %10s %10s\n", "metric", "groups", "rows", "qty", "range_sum_before", "range_sum_after", "delta%", "conflicts", "ineligible")
	for _, m := range r.SortedMetrics() {
		pct := 0.0
		if m.RangeSumBefore != 0 {
			pct = 100 * (m.RangeSumAfter - m.RangeSumBefore) / m.RangeSumBefore
		}
		fmt.Fprintf(&b, "  %-32s %10d %10d %14.2f %16.2f %16.2f %8.2f %10d %10d\n", m.Metric, m.Groups, m.RowsDeleted, m.QtyDeleted,
			m.RangeSumBefore, m.RangeSumAfter, pct, m.ConflictGroups, m.IneligibleGroups)
	}
	b.WriteString("\nper metric and year (groups by survivor day, rows by deleted day):\n")
	for _, m := range r.SortedMetrics() {
		years := make([]string, 0, len(m.Years))
		for y := range m.Years {
			years = append(years, y)
		}
		sort.Strings(years)
		for _, y := range years {
			v := m.Years[y]
			fmt.Fprintf(&b, "  %-32s %s groups=%d rows=%d qty=%.2f\n", m.Metric, y, v.Groups, v.RowsDeleted, v.QtyDeleted)
		}
	}
	if len(r.Samples) > 0 {
		b.WriteString("\nsample days (raw SUM(qty) of quality='ok' points on the local day):\n")
		for _, s := range r.Samples {
			fmt.Fprintf(&b, "  %-32s %s rows=%d before=%.2f after=%.2f\n", s.Metric, s.Day, s.RowsDeleted, s.Before, s.After)
		}
	}
	if len(r.Examples) > 0 {
		b.WriteString("\nexamples of groups kept (not collapsed):\n")
		for _, e := range r.Examples {
			fmt.Fprintf(&b, "  %s source=%q instant=%s %s: %s\n", e.Metric, e.Source, e.Instant.UTC().Format(time.DateTime), e.Action, strings.Join(e.Rows, " | "))
		}
	}
	return b.String()
}

// ErrImportLeaseRunning reports an Apple Health XML import in progress.
var ErrImportLeaseRunning = errors.New("an Apple Health XML import is running; retry after it finishes")

type importLeaseQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// refuseRunningImportLease fails while a live import lease exists. A lease
// whose heartbeat is older than abandonedRunningImportAge is abandoned.
func refuseRunningImportLease(ctx context.Context, q importLeaseQuerier) error {
	var running int
	if err := q.QueryRow(ctx, `SELECT count(*) FROM import_runs
		WHERE status='running' AND COALESCE(heartbeat_at, started_at) > now() - $1::interval`,
		fmt.Sprintf("%d seconds", int(abandonedRunningImportAge.Seconds()))).Scan(&running); err != nil {
		return fmt.Errorf("check active imports: %w", err)
	}
	if running > 0 {
		return ErrImportLeaseRunning
	}
	return nil
}

// holdImportDedupLock takes the tenant's import exclusion key (see
// import_dedup_lock.go) on a dedicated session for the whole apply run, then
// refuses if an import lease already exists. It never waits: an import that
// is creating or resolving its lease makes the run fail immediately. The
// window transactions run on other pooled sessions and take the journal row
// lock after this key, the documented order.
func (s *DB) holdImportDedupLock(ctx context.Context) (func(), error) {
	pool, ok := s.pool.(*pgxpool.Pool)
	if !ok {
		return nil, errors.New("instant dedup apply needs a connection pool")
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+importDedupLockKeySQL+`)`).Scan(&locked); err != nil {
		conn.Release()
		return nil, fmt.Errorf("take import exclusion lock: %w", err)
	}
	if !locked {
		conn.Release()
		return nil, errors.New("an Apple Health XML import (or another dedup run) holds the import exclusion lock; retry after it finishes")
	}
	release := func() {
		// A fresh context: the run's context may already be cancelled.
		unlockCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(`+importDedupLockKeySQL+`)`); err != nil {
			// Never return a session that may still hold the key to the pool.
			_ = conn.Conn().Close(unlockCtx)
		}
		conn.Release()
	}
	if err := refuseRunningImportLease(ctx, conn); err != nil {
		release()
		return nil, err
	}
	return release, nil
}
