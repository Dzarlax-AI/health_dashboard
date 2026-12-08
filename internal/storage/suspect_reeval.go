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
	// and with RevertRun); JournalTable+"_runs" reserves run ids. RunID names
	// the applied run and must not have been used before.
	JournalTable string
	RunID        string
	// RevertRun restores the quality of every point a previous applied run
	// changed, where the point is still exactly as that run left it.
	RevertRun string
	// ExampleLimit caps the example rows reported per metric.
	ExampleLimit int
}

// SuspectReevalChange is one point whose quality the run changes.
type SuspectReevalChange struct {
	PointID        int64    `json:"point_id"`
	HealthRecordID int64    `json:"health_record_id"`
	Metric         string   `json:"metric"`
	Date           string   `json:"date"`
	Source         string   `json:"source"`
	Qty            *float64 `json:"qty"`
	Old            string   `json:"old"`
	New            string   `json:"new"`
}

// SuspectReevalMetric summarises one metric.
type SuspectReevalMetric struct {
	Metric        string                `json:"metric"`
	Retired       bool                  `json:"retired"`
	From, To      string                `json:"-"`
	SuspectBefore int                   `json:"suspect_before"`
	Unflagged     int                   `json:"suspect_to_ok"`
	Flagged       int                   `json:"ok_to_suspect"`
	Dates         []string              `json:"dates"`
	Examples      []SuspectReevalChange `json:"examples"`
	// Applied counts the changes written (apply) or restored (revert).
	Applied int `json:"applied"`
	// Conflicts are points that changed since the plan (apply) or since the
	// run (revert) and were left as they are; Deleted points no longer exist.
	Conflicts int `json:"conflicts"`
	Deleted   int `json:"deleted"`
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
// in ascending date order exactly like the nightly sweep, and compares the
// result with metric_points. Retired metrics (body_mass, vo2_max) simply
// return every suspect flag in the range to ok. impossible flags are never
// touched; flags before From stay as they are and serve as baseline context.
//
// The plan is computed without locks and a dry run stops there. Apply first
// reserves the run id, then publishes the plan one calendar month at a time,
// each month in its own transaction under the cache-journal lock: a change is
// written only where the point still has the planned quality, quantity and
// receipt; it is journalled (run, point id, key, qty, receipt, old, new) in
// JournalTable so RevertRun can undo it; the dates are marked dirty through
// the normal journal (HRV repairs and withdrawals included) and their cached
// values for the metric are cleared like after the nightly sweep.
func (s *DB) ReevaluateSuspectFlags(ctx context.Context, opts SuspectReevalOptions) (*SuspectReevalReport, error) {
	if opts.RevertRun != "" {
		if opts.Apply || opts.RunID != "" || opts.From != "" || opts.To != "" || len(opts.Metrics) != 0 {
			return nil, errors.New("revert takes only the run id and the journal table")
		}
		return s.revertSuspectReeval(ctx, opts)
	}
	if opts.Apply && (opts.JournalTable == "" || opts.RunID == "") {
		return nil, errors.New("apply needs a journal table and a run id")
	}
	if !opts.Apply && (opts.JournalTable != "" || opts.RunID != "") {
		return nil, errors.New("a journal table and run id are only used with apply or revert")
	}
	for _, v := range []string{opts.From, opts.To} {
		if v != "" {
			if _, err := time.Parse(time.DateOnly, v); err != nil {
				return nil, fmt.Errorf("date %q: %w", v, err)
			}
		}
	}
	metrics, err := suspectReevalMetrics(opts.Metrics)
	if err != nil {
		return nil, err
	}
	if opts.To == "" {
		opts.To = s.TodayContext(ctx)
	}
	if opts.ExampleLimit <= 0 {
		opts.ExampleLimit = 10
	}
	journal := ""
	if opts.Apply {
		journal = pgx.Identifier{opts.JournalTable}.Sanitize()
		if err := s.ensureSuspectReevalJournal(ctx, opts.JournalTable); err != nil {
			return nil, err
		}
		if err := s.reserveSuspectReevalRun(ctx, opts, metrics); err != nil {
			return nil, err
		}
	}
	report := &SuspectReevalReport{Apply: opts.Apply, RunID: opts.RunID}
	for _, metric := range metrics {
		m, changes, err := s.planSuspectReeval(ctx, opts, metric)
		if m != nil {
			report.Metrics = append(report.Metrics, m)
		}
		if err != nil {
			return report, fmt.Errorf("re-evaluate %s: %w", metric, err)
		}
		if opts.Apply && len(changes) > 0 {
			if err := s.publishSuspectReeval(ctx, journal, opts.RunID, m, changes); err != nil {
				return report, fmt.Errorf("apply %s: %w", metric, err)
			}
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
	journal := pgx.Identifier{table}.Sanitize()
	runs := pgx.Identifier{table + "_runs"}.Sanitize()
	_, err := s.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+runs+` (
		run_id     TEXT PRIMARY KEY,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		from_date  TEXT,
		to_date    TEXT NOT NULL,
		metrics    TEXT[] NOT NULL
	);
	CREATE TABLE IF NOT EXISTS `+journal+` (
		run_id           TEXT NOT NULL REFERENCES `+runs+`(run_id),
		point_id         BIGINT NOT NULL,
		health_record_id BIGINT NOT NULL,
		metric_name      TEXT NOT NULL,
		date             TEXT NOT NULL,
		source           TEXT,
		qty              REAL,
		old_quality      TEXT NOT NULL,
		new_quality      TEXT NOT NULL,
		changed_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		reverted_at      TIMESTAMPTZ,
		PRIMARY KEY (run_id, point_id)
	)`)
	if err != nil {
		return fmt.Errorf("create journal tables: %w", err)
	}
	return nil
}

// reserveSuspectReevalRun claims the run id before anything is written, so
// two applies never share one journal key.
func (s *DB) reserveSuspectReevalRun(ctx context.Context, opts SuspectReevalOptions, metrics []string) error {
	runs := pgx.Identifier{opts.JournalTable + "_runs"}.Sanitize()
	var from *string
	if opts.From != "" {
		from = &opts.From
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO `+runs+` (run_id, from_date, to_date, metrics)
		VALUES ($1, $2, $3, $4) ON CONFLICT (run_id) DO NOTHING`, opts.RunID, from, opts.To, metrics)
	if err != nil {
		return fmt.Errorf("reserve run id: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("run id %q was already used; choose another", opts.RunID)
	}
	return nil
}

// planSuspectReeval computes one metric's changes in a read transaction that
// takes no lock and writes only a temporary table.
func (s *DB) planSuspectReeval(ctx context.Context, opts SuspectReevalOptions, metric string) (*SuspectReevalMetric, []SuspectReevalChange, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	from := opts.From
	if from == "" {
		var first *string
		if err := tx.QueryRow(ctx, `SELECT MIN(SUBSTRING(date,1,10)) FROM metric_points WHERE metric_name=$1`, metric).Scan(&first); err != nil {
			return nil, nil, err
		}
		if first == nil {
			return &SuspectReevalMetric{Metric: metric, Retired: retiredSuspectMetrics[metric]}, nil, nil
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
		return m, nil, err
	}
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM metric_points WHERE metric_name=$1 AND quality='suspect'
		AND SUBSTRING(date,1,10) BETWEEN $2 AND $3`, metric, from, opts.To).Scan(&m.SuspectBefore); err != nil {
		return m, nil, err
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
	return m, changes, nil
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
	if _, _, err := reevaluateSuspectWindowTx(ctx, tx, "suspect_replay", metric, from, to, SuspectSigma); err != nil {
		return nil, err
	}
	return querySuspectChanges(ctx, tx, `SELECT mp.id, mp.health_record_id, mp.metric_name, mp.date, COALESCE(mp.source,''), mp.qty, mp.quality, r.quality
		  FROM suspect_replay r JOIN metric_points mp ON mp.id=r.id
		 WHERE SUBSTRING(r.date,1,10) BETWEEN $1 AND $2
		   AND mp.quality IN ('ok','suspect') AND mp.quality<>r.quality
		 ORDER BY mp.date, mp.source, mp.id`, from, to)
}

func retiredSuspectChanges(ctx context.Context, tx pgx.Tx, metric, from, to string) ([]SuspectReevalChange, error) {
	return querySuspectChanges(ctx, tx, `SELECT id, health_record_id, metric_name, date, COALESCE(source,''), qty, quality, 'ok'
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
		if err := rows.Scan(&c.PointID, &c.HealthRecordID, &c.Metric, &c.Date, &c.Source, &c.Qty, &c.Old, &c.New); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// publishSuspectReeval writes one metric's plan in calendar-month batches.
func (s *DB) publishSuspectReeval(ctx context.Context, journal, runID string, m *SuspectReevalMetric, changes []SuspectReevalChange) error {
	byMonth := map[string][]SuspectReevalChange{}
	var months []string
	for _, c := range changes {
		month := c.Date[:len("2006-01")]
		if byMonth[month] == nil {
			months = append(months, month)
		}
		byMonth[month] = append(byMonth[month], c)
	}
	sort.Strings(months)
	for _, month := range months {
		batch := byMonth[month]
		applied, err := s.publishSuspectReevalBatch(ctx, journal, runID, m.Metric, batch)
		if err != nil {
			return fmt.Errorf("month %s: %w", month, err)
		}
		m.Applied += applied
		m.Conflicts += len(batch) - applied
	}
	return nil
}

func (s *DB) publishSuspectReevalBatch(ctx context.Context, journal, runID, metric string, batch []SuspectReevalChange) (int, error) {
	ids := make([]int64, len(batch))
	records := make([]int64, len(batch))
	qtys := make([]*float64, len(batch))
	olds := make([]string, len(batch))
	news := make([]string, len(batch))
	for i, c := range batch {
		ids[i], records[i], qtys[i], olds[i], news[i] = c.PointID, c.HealthRecordID, c.Qty, c.Old, c.New
	}
	applied := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Match ingestion's journal-before-point lock order.
		state, err := lockCacheMaintenanceRow(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `WITH plan AS (
				SELECT * FROM unnest($2::bigint[], $3::bigint[], $4::float8[], $5::text[], $6::text[])
				    AS p(id, health_record_id, qty, old_quality, new_quality)
			), upd AS (
				UPDATE metric_points mp SET quality=p.new_quality
				  FROM plan p
				 WHERE mp.id=p.id AND mp.quality=p.old_quality
				   AND mp.health_record_id=p.health_record_id
				   AND mp.qty IS NOT DISTINCT FROM p.qty::real
				RETURNING mp.id, mp.health_record_id, mp.metric_name, mp.date, mp.source, mp.qty, p.old_quality, p.new_quality
			), logged AS (
				INSERT INTO `+journal+` (run_id, point_id, health_record_id, metric_name, date, source, qty, old_quality, new_quality)
				SELECT $1, id, health_record_id, metric_name, date, source, qty, old_quality, new_quality FROM upd
			)
			SELECT id, SUBSTRING(date,1,10), COALESCE(qty > 0, false), new_quality FROM upd`,
			runID, ids, records, qtys, olds, news)
		if err != nil {
			return fmt.Errorf("apply quality changes: %w", err)
		}
		n, err := s.recordSuspectReevalRows(ctx, tx, state, metric, rows)
		applied = n
		return err
	})
	return applied, err
}

// recordSuspectReevalRows reads (id, date, positive, new quality) rows of
// changed points and, in the same transaction, journals them through the
// sweep's own path (recordSuspectRowsTx) and clears the metric's cached
// values on those dates (clearQualityChangedCaches), so a date that lost its
// last contributing sample is rebuilt rather than kept.
func (s *DB) recordSuspectReevalRows(ctx context.Context, tx pgx.Tx, state CacheMaintenanceState, metric string, rows pgx.Rows) (int, error) {
	defer rows.Close()
	var flagged, unflagged []suspectRow
	for rows.Next() {
		var r suspectRow
		var quality string
		if err := rows.Scan(&r.id, &r.date, &r.positive, &quality); err != nil {
			return 0, err
		}
		if quality == "suspect" {
			flagged = append(flagged, r)
		} else {
			unflagged = append(unflagged, r)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	rows.Close()
	dates, projection, err := s.recordSuspectRowsTx(ctx, tx, state, metric, flagged, unflagged)
	if err != nil {
		return 0, fmt.Errorf("mark dirty dates: %w", err)
	}
	if len(dates) > 0 {
		unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
		if err := unit.clearQualityChangedCaches(ctx, dates, map[string][]string{metric: projection}); err != nil {
			return 0, err
		}
	}
	return len(flagged) + len(unflagged), nil
}

// revertSuspectReeval undoes one applied run, metric by metric and month by
// month. A point is restored only while it still has the quality, quantity
// and receipt the run left; other points are reported as conflicts (or as
// deleted) and stay pending in the journal.
func (s *DB) revertSuspectReeval(ctx context.Context, opts SuspectReevalOptions) (*SuspectReevalReport, error) {
	if opts.JournalTable == "" {
		return nil, errors.New("revert needs the journal table")
	}
	journal := pgx.Identifier{opts.JournalTable}.Sanitize()
	report := &SuspectReevalReport{Apply: true, Revert: true, RunID: opts.RevertRun}
	rows, err := s.pool.Query(ctx, `SELECT metric_name, SUBSTRING(date,1,7) AS month FROM `+journal+`
		 WHERE run_id=$1 AND reverted_at IS NULL GROUP BY 1, 2 ORDER BY 1, 2`, opts.RevertRun)
	if err != nil {
		return nil, fmt.Errorf("read journal: %w", err)
	}
	type unit struct{ metric, month string }
	var units []unit
	for rows.Next() {
		var u unit
		if err := rows.Scan(&u.metric, &u.month); err != nil {
			rows.Close()
			return nil, err
		}
		units = append(units, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	byMetric := map[string]*SuspectReevalMetric{}
	for _, u := range units {
		m := byMetric[u.metric]
		if m == nil {
			m = &SuspectReevalMetric{Metric: u.metric, Retired: retiredSuspectMetrics[u.metric]}
			byMetric[u.metric] = m
			report.Metrics = append(report.Metrics, m)
		}
		if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			state, err := lockCacheMaintenanceRow(ctx, tx)
			if err != nil {
				return err
			}
			var pending, deleted int
			if err := tx.QueryRow(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE mp.id IS NULL)
				  FROM `+journal+` j LEFT JOIN metric_points mp ON mp.id=j.point_id
				 WHERE j.run_id=$1 AND j.metric_name=$2 AND SUBSTRING(j.date,1,7)=$3 AND j.reverted_at IS NULL`,
				opts.RevertRun, u.metric, u.month).Scan(&pending, &deleted); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `WITH upd AS (
					UPDATE metric_points mp SET quality=j.old_quality
					  FROM `+journal+` j
					 WHERE j.run_id=$1 AND j.metric_name=$2 AND SUBSTRING(j.date,1,7)=$3 AND j.reverted_at IS NULL
					   AND mp.id=j.point_id AND mp.quality=j.new_quality
					   AND mp.health_record_id=j.health_record_id
					   AND mp.qty IS NOT DISTINCT FROM j.qty
					RETURNING mp.id, mp.date, mp.qty, j.old_quality
				), marked AS (
					UPDATE `+journal+` j SET reverted_at=NOW()
					  FROM upd WHERE j.run_id=$1 AND j.point_id=upd.id
				)
				SELECT id, SUBSTRING(date,1,10), COALESCE(qty > 0, false), old_quality FROM upd`,
				opts.RevertRun, u.metric, u.month)
			if err != nil {
				return err
			}
			n, err := s.recordSuspectReevalRows(ctx, tx, state, u.metric, rows)
			if err != nil {
				return err
			}
			m.Applied += n
			m.Deleted += deleted
			m.Conflicts += pending - deleted - n
			return nil
		}); err != nil {
			return report, fmt.Errorf("revert %s %s: %w", u.metric, u.month, err)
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
			fmt.Fprintf(&b, "%-24s restored=%d conflicts=%d deleted=%d\n", m.Metric, m.Applied, m.Conflicts, m.Deleted)
			continue
		}
		rule := "replay"
		if m.Retired {
			rule = "retired"
		}
		fmt.Fprintf(&b, "%-24s rule=%-7s range=%s..%s suspect_before=%d suspect->ok=%d ok->suspect=%d suspect_after=%d dates=%d",
			m.Metric, rule, m.From, m.To, m.SuspectBefore, m.Unflagged, m.Flagged, m.SuspectBefore-m.Unflagged+m.Flagged, len(m.Dates))
		if r.Apply {
			fmt.Fprintf(&b, " applied=%d conflicts=%d", m.Applied, m.Conflicts)
		}
		b.WriteString("\n")
		for _, c := range m.Examples {
			qty := "null"
			if c.Qty != nil {
				qty = fmt.Sprintf("%.2f", *c.Qty)
			}
			fmt.Fprintf(&b, "    %s %-20s %8s %s -> %s\n", c.Date, c.Source, qty, c.Old, c.New)
		}
	}
	return b.String()
}
