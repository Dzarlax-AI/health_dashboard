package storage

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// SuspectReevalOptions configures ReevaluateSuspectFlags.
type SuspectReevalOptions struct {
	// From and To bound the local dates (YYYY-MM-DD, inclusive) whose flags
	// are re-evaluated. Empty From means the metric's first date; empty To
	// means the tenant-local today.
	From, To string
	// Metrics narrows the run; empty means every eligible and retired metric.
	Metrics []string
	// Apply writes the result; otherwise the run is a read-only dry run.
	Apply bool
	// JournalTable receives one row per changed point (required with Apply
	// and with RevertRun). RunID names the applied run in it.
	JournalTable string
	RunID        string
	// RevertRun restores the quality of every point a previous applied run
	// changed, where the point still holds the value that run wrote.
	RevertRun string
	// ExampleLimit caps the example rows reported per metric.
	ExampleLimit int
}

// SuspectReevalChange is one point whose quality the run changes.
type SuspectReevalChange struct {
	PointID int64   `json:"point_id"`
	Metric  string  `json:"metric"`
	Date    string  `json:"date"`
	Source  string  `json:"source"`
	Qty     float64 `json:"qty"`
	Old     string  `json:"old"`
	New     string  `json:"new"`
}

// SuspectReevalMetric summarises one metric.
type SuspectReevalMetric struct {
	Metric        string                `json:"metric"`
	Retired       bool                  `json:"retired"`
	From, To      string                `json:"-"`
	Unflagged     int                   `json:"suspect_to_ok"`
	Flagged       int                   `json:"ok_to_suspect"`
	SuspectBefore int                   `json:"suspect_before"`
	Dates         []string              `json:"dates"`
	Examples      []SuspectReevalChange `json:"examples"`
	AppliedCount  int                   `json:"applied"`
}

// SuspectReevalReport is the outcome of ReevaluateSuspectFlags.
type SuspectReevalReport struct {
	Apply   bool
	Revert  bool
	RunID   string
	Metrics []*SuspectReevalMetric
}

// ReevaluateSuspectFlags re-derives the suspect flags of a date range under
// the current rule (suspectPointsSQL). For a z-eligible metric it copies the
// metric's points from From-SuspectBaselineDays to To into a temporary table,
// returns that copy's suspect flags inside the range to ok, replays the range
// in ascending date order exactly like consecutive nightly sweeps, and
// compares the result with metric_points. Retired metrics (body_mass,
// vo2_max) simply return every suspect flag in the range to ok. impossible
// flags are never touched; flags before From stay as they are and serve as
// baseline context.
//
// A dry run only reads metric_points. Apply, per metric in one transaction
// under the cache-journal lock: writes each change whose point still holds
// the old quality, journals (run, point id, key, old, new) in JournalTable so
// RevertRun can undo it, and marks the affected dates dirty through the
// normal journal (HRV repairs and aggregate withdrawals included).
func (s *DB) ReevaluateSuspectFlags(ctx context.Context, opts SuspectReevalOptions) (*SuspectReevalReport, error) {
	if opts.RevertRun != "" {
		return s.revertSuspectReeval(ctx, opts)
	}
	if opts.Apply && (opts.JournalTable == "" || opts.RunID == "") {
		return nil, errors.New("apply needs a journal table and a run id")
	}
	if !opts.Apply && opts.JournalTable != "" {
		return nil, errors.New("a journal table is only used with apply")
	}
	for _, v := range []string{opts.From, opts.To} {
		if v != "" {
			if _, err := time.Parse(time.DateOnly, v); err != nil {
				return nil, fmt.Errorf("date %q: %w", v, err)
			}
		}
	}
	if opts.To == "" {
		opts.To = s.TodayContext(ctx)
	}
	if opts.ExampleLimit <= 0 {
		opts.ExampleLimit = 10
	}
	metrics, err := suspectReevalMetrics(opts.Metrics)
	if err != nil {
		return nil, err
	}
	journal := ""
	if opts.Apply {
		journal = pgx.Identifier{opts.JournalTable}.Sanitize()
		if err := s.ensureSuspectReevalJournal(ctx, journal); err != nil {
			return nil, err
		}
	}
	report := &SuspectReevalReport{Apply: opts.Apply, RunID: opts.RunID}
	for _, metric := range metrics {
		m, err := s.reevaluateSuspectMetric(ctx, opts, journal, metric)
		if m != nil {
			report.Metrics = append(report.Metrics, m)
		}
		if err != nil {
			return report, fmt.Errorf("re-evaluate %s: %w", metric, err)
		}
	}
	return report, nil
}

func suspectReevalMetrics(requested []string) ([]string, error) {
	var all []string
	for _, name := range auditedMetrics {
		if zScoreEligible[name] || retiredSuspectMetrics[name] {
			all = append(all, name)
		}
	}
	if len(requested) == 0 {
		return all, nil
	}
	var out []string
	for _, name := range requested {
		if !zScoreEligible[name] && !retiredSuspectMetrics[name] {
			return nil, fmt.Errorf("metric %q has no suspect rule", name)
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

func (s *DB) ensureSuspectReevalJournal(ctx context.Context, table string) error {
	_, err := s.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+table+` (
		run_id      TEXT NOT NULL,
		point_id    BIGINT NOT NULL,
		metric_name TEXT NOT NULL,
		date        TEXT NOT NULL,
		source      TEXT,
		qty         REAL,
		old_quality TEXT NOT NULL,
		new_quality TEXT NOT NULL,
		changed_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		reverted_at TIMESTAMPTZ,
		PRIMARY KEY (run_id, point_id)
	)`)
	if err != nil {
		return fmt.Errorf("create journal table: %w", err)
	}
	return nil
}

func (s *DB) reevaluateSuspectMetric(ctx context.Context, opts SuspectReevalOptions, journal, metric string) (*SuspectReevalMetric, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var state CacheMaintenanceState
	if opts.Apply {
		// Match ingestion's journal-before-point lock order.
		if state, err = lockCacheMaintenanceRow(ctx, tx); err != nil {
			return nil, err
		}
	}
	from := opts.From
	if from == "" {
		var first *string
		if err := tx.QueryRow(ctx, `SELECT MIN(SUBSTRING(date,1,10)) FROM metric_points WHERE metric_name=$1`, metric).Scan(&first); err != nil {
			return nil, err
		}
		if first == nil {
			return &SuspectReevalMetric{Metric: metric, Retired: retiredSuspectMetrics[metric]}, nil
		}
		from = *first
	}
	m := &SuspectReevalMetric{Metric: metric, Retired: retiredSuspectMetrics[metric], From: from, To: opts.To}
	var changes []SuspectReevalChange
	if m.Retired {
		changes, err = retiredSuspectChanges(ctx, tx, metric, from, opts.To)
	} else {
		changes, err = replaySuspectChanges(ctx, tx, metric, from, opts.To)
	}
	if err != nil {
		return m, err
	}
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM metric_points WHERE metric_name=$1 AND quality='suspect'
		AND SUBSTRING(date,1,10) BETWEEN $2 AND $3`, metric, from, opts.To).Scan(&m.SuspectBefore); err != nil {
		return m, err
	}
	dates := map[string]struct{}{}
	for _, c := range changes {
		if c.New == "ok" {
			m.Unflagged++
		} else {
			m.Flagged++
		}
		dates[c.Date[:len(time.DateOnly)]] = struct{}{}
		if len(m.Examples) < opts.ExampleLimit {
			m.Examples = append(m.Examples, c)
		}
	}
	m.Dates = uniqueSortedDates(cacheDateSetKeys(dates))
	if !opts.Apply || len(changes) == 0 {
		return m, nil
	}
	applied, err := s.applySuspectReeval(ctx, tx, state, journal, opts.RunID, metric, changes)
	if err != nil {
		return m, err
	}
	m.AppliedCount = applied
	return m, tx.Commit(ctx)
}

// replaySuspectChanges computes the replayed flags of metric on a temporary
// copy and returns the points whose quality would change.
func replaySuspectChanges(ctx context.Context, tx pgx.Tx, metric, from, to string) ([]SuspectReevalChange, error) {
	baselineFrom, err := suspectBaselineFrom(from)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DROP TABLE IF EXISTS pg_temp.suspect_replay`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE suspect_replay ON COMMIT DROP AS
		SELECT id, health_record_id, metric_name, date, source, qty, quality
		  FROM metric_points
		 WHERE metric_name=$1 AND SUBSTRING(date,1,10) BETWEEN $2 AND $3`, metric, baselineFrom, to); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `CREATE INDEX ON suspect_replay (SUBSTRING(date,1,10))`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE suspect_replay SET quality='ok'
		 WHERE quality='suspect' AND SUBSTRING(date,1,10) BETWEEN $1 AND $2`, from, to); err != nil {
		return nil, err
	}
	dates, err := suspectCandidateDates(ctx, tx, "suspect_replay", metric, from, to)
	if err != nil {
		return nil, err
	}
	if _, err := markSuspectDatesTx(ctx, tx, "suspect_replay", metric, dates, SuspectSigma, ""); err != nil {
		return nil, err
	}
	return querySuspectChanges(ctx, tx, `SELECT mp.id, mp.metric_name, mp.date, COALESCE(mp.source,''), COALESCE(mp.qty,0), mp.quality, r.quality
		  FROM suspect_replay r JOIN metric_points mp ON mp.id=r.id
		 WHERE SUBSTRING(r.date,1,10) BETWEEN $1 AND $2
		   AND mp.quality IN ('ok','suspect') AND mp.quality<>r.quality
		 ORDER BY mp.date, mp.source, mp.id`, from, to)
}

func retiredSuspectChanges(ctx context.Context, tx pgx.Tx, metric, from, to string) ([]SuspectReevalChange, error) {
	return querySuspectChanges(ctx, tx, `SELECT id, metric_name, date, COALESCE(source,''), COALESCE(qty,0), quality, 'ok'
		  FROM metric_points
		 WHERE metric_name=$1 AND quality='suspect' AND SUBSTRING(date,1,10) BETWEEN $2 AND $3
		 ORDER BY date, source, id`, metric, from, to)
}

func querySuspectChanges(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]SuspectReevalChange, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SuspectReevalChange
	for rows.Next() {
		var c SuspectReevalChange
		if err := rows.Scan(&c.PointID, &c.Metric, &c.Date, &c.Source, &c.Qty, &c.Old, &c.New); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// applySuspectReeval writes the changes whose point still holds the old
// quality, journals them and marks their dates dirty.
func (s *DB) applySuspectReeval(ctx context.Context, tx pgx.Tx, state CacheMaintenanceState, journal, runID, metric string, changes []SuspectReevalChange) (int, error) {
	ids := make([]int64, len(changes))
	olds := make([]string, len(changes))
	news := make([]string, len(changes))
	for i, c := range changes {
		ids[i], olds[i], news[i] = c.PointID, c.Old, c.New
	}
	rows, err := tx.Query(ctx, `WITH plan AS (
			SELECT * FROM unnest($2::bigint[], $3::text[], $4::text[]) AS p(id, old_quality, new_quality)
		), upd AS (
			UPDATE metric_points mp SET quality=p.new_quality
			  FROM plan p
			 WHERE mp.id=p.id AND mp.quality=p.old_quality
			RETURNING mp.id, mp.metric_name, mp.date, mp.source, mp.qty, p.old_quality, p.new_quality
		), logged AS (
			INSERT INTO `+journal+` (run_id, point_id, metric_name, date, source, qty, old_quality, new_quality)
			SELECT $1, id, metric_name, date, source, qty, old_quality, new_quality FROM upd
		)
		SELECT SUBSTRING(date,1,10), qty > 0, new_quality FROM upd`, runID, ids, olds, news)
	if err != nil {
		return 0, fmt.Errorf("apply quality changes: %w", err)
	}
	return s.recordSuspectReevalRows(ctx, tx, state, metric, rows)
}

// recordSuspectReevalRows marks the dates of changed points dirty. Points
// that became suspect withdraw their daily cell; any positive HRV change
// queues an HRV repair for its date.
func (s *DB) recordSuspectReevalRows(ctx context.Context, tx pgx.Tx, state CacheMaintenanceState, metric string, rows pgx.Rows) (int, error) {
	defer rows.Close()
	dirty := map[string]struct{}{}
	withdrawn := map[string]struct{}{}
	hrv := map[string]struct{}{}
	n := 0
	for rows.Next() {
		var day, quality string
		var positive *bool
		if err := rows.Scan(&day, &positive, &quality); err != nil {
			return 0, err
		}
		n++
		dirty[day] = struct{}{}
		if positive != nil && *positive {
			if quality == "suspect" {
				withdrawn[day] = struct{}{}
			}
			if metric == "heart_rate_variability" {
				hrv[day] = struct{}{}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	rows.Close()
	if n == 0 {
		return 0, nil
	}
	withdrawals := withdrawalCells(metric, uniqueSortedDates(cacheDateSetKeys(withdrawn)))
	if err := s.recordCacheDirtyWithHRVRepairsTx(ctx, tx, state, uniqueSortedDates(cacheDateSetKeys(dirty)),
		uniqueSortedDates(cacheDateSetKeys(hrv)), withdrawals); err != nil {
		return 0, fmt.Errorf("mark dirty dates: %w", err)
	}
	return n, nil
}

// revertSuspectReeval undoes one applied run, metric by metric.
func (s *DB) revertSuspectReeval(ctx context.Context, opts SuspectReevalOptions) (*SuspectReevalReport, error) {
	if opts.JournalTable == "" {
		return nil, errors.New("revert needs the journal table")
	}
	journal := pgx.Identifier{opts.JournalTable}.Sanitize()
	report := &SuspectReevalReport{Apply: true, Revert: true, RunID: opts.RevertRun}
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT metric_name FROM `+journal+` WHERE run_id=$1 AND reverted_at IS NULL ORDER BY 1`, opts.RevertRun)
	if err != nil {
		return nil, fmt.Errorf("read journal: %w", err)
	}
	var metrics []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, err
		}
		metrics = append(metrics, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, metric := range metrics {
		m := &SuspectReevalMetric{Metric: metric, Retired: retiredSuspectMetrics[metric]}
		report.Metrics = append(report.Metrics, m)
		if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			state, err := lockCacheMaintenanceRow(ctx, tx)
			if err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `WITH upd AS (
					UPDATE metric_points mp SET quality=j.old_quality
					  FROM `+journal+` j
					 WHERE j.run_id=$1 AND j.metric_name=$2 AND j.reverted_at IS NULL
					   AND mp.id=j.point_id AND mp.quality=j.new_quality
					RETURNING mp.id, mp.date, mp.qty, j.old_quality
				), marked AS (
					UPDATE `+journal+` j SET reverted_at=NOW()
					 WHERE j.run_id=$1 AND j.metric_name=$2 AND j.reverted_at IS NULL
				)
				SELECT SUBSTRING(date,1,10), qty > 0, old_quality FROM upd`, opts.RevertRun, metric)
			if err != nil {
				return err
			}
			n, err := s.recordSuspectReevalRows(ctx, tx, state, metric, rows)
			m.AppliedCount = n
			return err
		}); err != nil {
			return report, fmt.Errorf("revert %s: %w", metric, err)
		}
	}
	return report, nil
}

// FormatSuspectReevalReport renders the report for the operator.
func FormatSuspectReevalReport(r *SuspectReevalReport) string {
	var b strings.Builder
	switch {
	case r.Revert:
		fmt.Fprintf(&b, "Suspect re-evaluation REVERT of run %s\n", r.RunID)
	case r.Apply:
		fmt.Fprintf(&b, "Suspect re-evaluation APPLY run %s\n", r.RunID)
	default:
		b.WriteString("Suspect re-evaluation DRY RUN (nothing written)\n")
	}
	for _, m := range r.Metrics {
		if r.Revert {
			fmt.Fprintf(&b, "%-24s restored=%d\n", m.Metric, m.AppliedCount)
			continue
		}
		rule := "replay"
		if m.Retired {
			rule = "retired"
		}
		fmt.Fprintf(&b, "%-24s rule=%-7s range=%s..%s suspect_before=%d suspect->ok=%d ok->suspect=%d suspect_after=%d dates=%d",
			m.Metric, rule, m.From, m.To, m.SuspectBefore, m.Unflagged, m.Flagged, m.SuspectBefore-m.Unflagged+m.Flagged, len(m.Dates))
		if r.Apply {
			fmt.Fprintf(&b, " applied=%d", m.AppliedCount)
		}
		b.WriteString("\n")
		for _, c := range m.Examples {
			fmt.Fprintf(&b, "    %s %-20s %8.2f %s -> %s\n", c.Date, c.Source, c.Qty, c.Old, c.New)
		}
	}
	return b.String()
}
