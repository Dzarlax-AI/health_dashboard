package storage

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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
	Apply  bool
	Revert bool
	RunID  string
	// RunStatus is the run's status before a revert (applying or applied for
	// an interrupted or a complete apply, reverted for a repeated revert).
	RunStatus string
	Metrics   []*SuspectReevalMetric
}

// suspectReevalHooks lets tests act between a month's recompute and its
// publish, and fail a month before it commits.
var suspectReevalHooks struct {
	afterPlan    func(metric, month string) error
	beforeCommit func(metric, month string) error
}

// ReevaluateSuspectFlags re-derives the suspect flags of a date range under
// the current rule (suspectPointsSQL). For a z-eligible metric it copies the
// metric's points from From-SuspectBaselineDays to To into a temporary table,
// returns that copy's suspect flags inside the range to ok, replays the range
// in ascending date order exactly like the nightly sweep, and compares the
// result with the copy's own former state. Retired metrics (body_mass,
// vo2_max) simply return every suspect flag in the range to ok. impossible
// flags are never touched; flags before From stay as they are and serve as
// baseline context.
//
// A dry run computes that plan without locks and writes nothing. Apply and
// revert hold a session advisory lock on the journal table for the whole
// command (a second apply or revert of the same journal fails fast). Apply
// reserves the run id in JournalTable+"_runs" (status applying, then
// applied) and walks the range one calendar month at a time; each month is
// one transaction that takes the cache-journal lock, recomputes that month's
// verdicts from the committed state (the month plus its 30-day lead, so
// earlier months' results and any newer data count), and publishes them
// guarded by the snapshot's quality, qty and health_record_id. Each change is
// journalled (run, point id, key, qty, receipt, old, new), its date is marked
// dirty through the normal journal (HRV repairs and withdrawals included) and
// the metric's cached values on the date are cleared like after the nightly
// sweep. Counts reach the report only after their month commits.
func (s *DB) ReevaluateSuspectFlags(ctx context.Context, opts SuspectReevalOptions) (*SuspectReevalReport, error) {
	if opts.RevertRun != "" {
		if opts.Apply || opts.RunID != "" || opts.From != "" || opts.To != "" || len(opts.Metrics) != 0 {
			return nil, errors.New("revert takes only the run id and the journal table")
		}
		if opts.JournalTable == "" {
			return nil, errors.New("revert needs the journal table")
		}
		release, err := s.lockSuspectReevalJournal(ctx, opts.JournalTable)
		if err != nil {
			return nil, err
		}
		defer release()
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
	report := &SuspectReevalReport{Apply: opts.Apply, RunID: opts.RunID}
	if !opts.Apply {
		for _, metric := range metrics {
			m, err := s.planSuspectReeval(ctx, opts, metric)
			if m != nil {
				report.Metrics = append(report.Metrics, m)
			}
			if err != nil {
				return report, fmt.Errorf("re-evaluate %s: %w", metric, err)
			}
		}
		return report, nil
	}

	release, err := s.lockSuspectReevalJournal(ctx, opts.JournalTable)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := s.ensureSuspectReevalJournal(ctx, opts.JournalTable); err != nil {
		return nil, err
	}
	if err := s.reserveSuspectReevalRun(ctx, opts, metrics); err != nil {
		return nil, err
	}
	journal := pgx.Identifier{opts.JournalTable}.Sanitize()
	for _, metric := range metrics {
		m := &SuspectReevalMetric{Metric: metric, Retired: retiredSuspectMetrics[metric], To: opts.To}
		report.Metrics = append(report.Metrics, m)
		if err := s.applySuspectReevalMetric(ctx, opts, journal, m); err != nil {
			return report, fmt.Errorf("apply %s: %w", metric, err)
		}
	}
	runs := pgx.Identifier{opts.JournalTable + "_runs"}.Sanitize()
	if _, err := s.pool.Exec(ctx, `UPDATE `+runs+` SET status='applied', finished_at=NOW() WHERE run_id=$1`, opts.RunID); err != nil {
		return report, fmt.Errorf("mark run applied: %w", err)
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

// lockSuspectReevalJournal takes a session advisory lock keyed on the
// journal table for the whole apply or revert, on a connection held until
// release. It fails at once when another command holds it. The command's
// transactions use further connections, so the pool needs at least two.
func (s *DB) lockSuspectReevalJournal(ctx context.Context, table string) (func(), error) {
	pool, ok := s.pool.(*pgxpool.Pool)
	if !ok {
		return nil, errors.New("suspect re-evaluation needs a connection pool")
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	var got bool
	if err := conn.QueryRow(ctx, suspectReevalLockSQL("pg_try_advisory_lock"), table).Scan(&got); err != nil {
		conn.Release()
		return nil, fmt.Errorf("lock journal %s: %w", table, err)
	}
	if !got {
		conn.Release()
		return nil, fmt.Errorf("another suspect re-evaluation apply or revert is running on journal %s", table)
	}
	return func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = conn.Exec(unlockCtx, suspectReevalLockSQL("pg_advisory_unlock"), table)
		conn.Release()
	}, nil
}

func suspectReevalLockSQL(fn string) string {
	return `SELECT ` + fn + `(hashtext('suspect_reeval'), hashtext(current_schema() || '.' || $1))`
}

func (s *DB) ensureSuspectReevalJournal(ctx context.Context, table string) error {
	journal := pgx.Identifier{table}.Sanitize()
	runs := pgx.Identifier{table + "_runs"}.Sanitize()
	_, err := s.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+runs+` (
		run_id      TEXT PRIMARY KEY,
		status      TEXT NOT NULL DEFAULT 'applying',
		created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		finished_at TIMESTAMPTZ,
		reverted_at TIMESTAMPTZ,
		from_date   TEXT,
		to_date     TEXT NOT NULL,
		metrics     TEXT[] NOT NULL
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

// reserveSuspectReevalRun claims the run id (status applying) before
// anything is written, so two applies never share one journal key.
func (s *DB) reserveSuspectReevalRun(ctx context.Context, opts SuspectReevalOptions, metrics []string) error {
	runs := pgx.Identifier{opts.JournalTable + "_runs"}.Sanitize()
	var from *string
	if opts.From != "" {
		from = &opts.From
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO `+runs+` (run_id, status, from_date, to_date, metrics)
		VALUES ($1, 'applying', $2, $3, $4) ON CONFLICT (run_id) DO NOTHING`, opts.RunID, from, opts.To, metrics)
	if err != nil {
		return fmt.Errorf("reserve run id: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("run id %q was already used; choose another", opts.RunID)
	}
	return nil
}

// suspectReevalFrom resolves an empty From to the metric's first date. It
// returns "" when the metric has no points.
func suspectReevalFrom(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, metric, from string) (string, error) {
	if from != "" {
		return from, nil
	}
	var first *string
	if err := q.QueryRow(ctx, `SELECT MIN(SUBSTRING(date,1,10)) FROM metric_points WHERE metric_name=$1`, metric).Scan(&first); err != nil {
		return "", err
	}
	if first == nil {
		return "", nil
	}
	return *first, nil
}

// planSuspectReeval is the dry run of one metric: a read transaction that
// takes no lock and writes only a temporary table.
func (s *DB) planSuspectReeval(ctx context.Context, opts SuspectReevalOptions, metric string) (*SuspectReevalMetric, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	m := &SuspectReevalMetric{Metric: metric, Retired: retiredSuspectMetrics[metric], To: opts.To}
	from, err := suspectReevalFrom(ctx, tx, metric, opts.From)
	if err != nil || from == "" {
		return m, err
	}
	m.From = from
	changes, err := suspectReevalChanges(ctx, tx, metric, m.Retired, from, opts.To)
	if err != nil {
		return m, err
	}
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM metric_points WHERE metric_name=$1 AND quality='suspect'
		AND SUBSTRING(date,1,10) BETWEEN $2 AND $3`, metric, from, opts.To).Scan(&m.SuspectBefore); err != nil {
		return m, err
	}
	m.addChanges(changes, opts.ExampleLimit)
	return m, nil
}

// addChanges folds changes (planned in a dry run, written in apply) into
// the metric's counts, dates and examples.
func (m *SuspectReevalMetric) addChanges(changes []SuspectReevalChange, exampleLimit int) {
	dates := map[string]struct{}{}
	for _, d := range m.Dates {
		dates[d] = struct{}{}
	}
	for _, c := range changes {
		if c.New == "ok" {
			m.Unflagged++
		} else {
			m.Flagged++
		}
		dates[c.Date[:len(time.DateOnly)]] = struct{}{}
		if len(m.Examples) < exampleLimit {
			m.Examples = append(m.Examples, c)
		}
	}
	m.Dates = uniqueSortedDates(cacheDateSetKeys(dates))
}

func suspectReevalChanges(ctx context.Context, tx pgx.Tx, metric string, retired bool, from, to string) ([]SuspectReevalChange, error) {
	if retired {
		return retiredSuspectChanges(ctx, tx, metric, from, to)
	}
	return replaySuspectChanges(ctx, tx, metric, from, to)
}

// replaySuspectChanges replays the dates from..to of metric on a temporary
// copy of the transaction's snapshot and returns the points whose quality
// would change. Quality, qty and health_record_id all come from that one
// snapshot, so a later write to a point fails the publish guard instead of
// pairing an old verdict with a new reading.
func replaySuspectChanges(ctx context.Context, tx pgx.Tx, metric, from, to string) ([]SuspectReevalChange, error) {
	baselineFrom, err := suspectBaselineFrom(from)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DROP TABLE IF EXISTS pg_temp.suspect_replay`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE suspect_replay ON COMMIT DROP AS
		SELECT id, health_record_id, metric_name, date, source, qty, quality, quality AS snapshot_quality
		  FROM metric_points
		 WHERE metric_name=$1 AND SUBSTRING(date,1,10) BETWEEN $2 AND $3`, metric, baselineFrom, to); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `CREATE INDEX ON suspect_replay (SUBSTRING(date,1,10))`); err != nil {
		return nil, err
	}
	// Fresh temp tables have no statistics; without them the planner picks
	// nested loops for the per-date median/MAD and one date can take seconds.
	if _, err := tx.Exec(ctx, `ANALYZE suspect_replay`); err != nil {
		return nil, err
	}
	if _, _, err := reevaluateSuspectWindowTx(ctx, tx, "suspect_replay", metric, from, to, SuspectSigma); err != nil {
		return nil, err
	}
	return querySuspectChanges(ctx, tx, `SELECT id, health_record_id, metric_name, date, COALESCE(source,''), qty, snapshot_quality, quality
		  FROM suspect_replay
		 WHERE SUBSTRING(date,1,10) BETWEEN $1 AND $2
		   AND snapshot_quality IN ('ok','suspect') AND snapshot_quality<>quality
		 ORDER BY date, source, id`, from, to)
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

// suspectReevalMonths splits from..to into calendar-month windows.
func suspectReevalMonths(from, to string) ([][2]string, error) {
	first, err := time.Parse(time.DateOnly, from)
	if err != nil {
		return nil, err
	}
	last, err := time.Parse(time.DateOnly, to)
	if err != nil {
		return nil, err
	}
	var out [][2]string
	for start := first; !start.After(last); {
		next := time.Date(start.Year(), start.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		end := next.AddDate(0, 0, -1)
		if end.After(last) {
			end = last
		}
		out = append(out, [2]string{start.Format(time.DateOnly), end.Format(time.DateOnly)})
		start = next
	}
	return out, nil
}

// applySuspectReevalMetric applies one metric month by month.
func (s *DB) applySuspectReevalMetric(ctx context.Context, opts SuspectReevalOptions, journal string, m *SuspectReevalMetric) error {
	from, err := suspectReevalFrom(ctx, s.pool, m.Metric, opts.From)
	if err != nil || from == "" {
		return err
	}
	m.From = from
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM metric_points WHERE metric_name=$1 AND quality='suspect'
		AND SUBSTRING(date,1,10) BETWEEN $2 AND $3`, m.Metric, from, opts.To).Scan(&m.SuspectBefore); err != nil {
		return err
	}
	months, err := suspectReevalMonths(from, opts.To)
	if err != nil {
		return err
	}
	for _, window := range months {
		written, conflicts, err := s.applySuspectReevalMonth(ctx, journal, opts.RunID, m.Metric, m.Retired, window[0], window[1])
		if err != nil {
			return fmt.Errorf("month %s: %w", window[0][:7], err)
		}
		// Counted only once the month has committed.
		m.Applied += len(written)
		m.Conflicts += conflicts
		m.addChanges(written, opts.ExampleLimit)
	}
	return nil
}

// applySuspectReevalMonth is one bounded transaction: lock the cache
// journal, recompute the month's verdicts from the committed state and
// publish them guarded by the snapshot. It returns the written changes and
// the number of planned changes the guard skipped.
func (s *DB) applySuspectReevalMonth(ctx context.Context, journal, runID, metric string, retired bool, from, to string) ([]SuspectReevalChange, int, error) {
	var written []SuspectReevalChange
	conflicts := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Match ingestion's journal-before-point lock order.
		state, err := lockCacheMaintenanceRow(ctx, tx)
		if err != nil {
			return err
		}
		changes, err := suspectReevalChanges(ctx, tx, metric, retired, from, to)
		if err != nil {
			return err
		}
		if hook := suspectReevalHooks.afterPlan; hook != nil {
			if err := hook(metric, from[:7]); err != nil {
				return err
			}
		}
		if len(changes) > 0 {
			ids, err := s.publishSuspectReevalChanges(ctx, tx, state, journal, runID, metric, changes)
			if err != nil {
				return err
			}
			for _, c := range changes {
				if ids[c.PointID] {
					written = append(written, c)
				}
			}
			conflicts = len(changes) - len(written)
		}
		if hook := suspectReevalHooks.beforeCommit; hook != nil {
			return hook(metric, from[:7])
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return written, conflicts, nil
}

// publishSuspectReevalChanges writes the changes whose point still has the
// snapshot's quality, qty and health_record_id, journals them and records
// them like the sweep. It returns the ids written.
func (s *DB) publishSuspectReevalChanges(ctx context.Context, tx pgx.Tx, state CacheMaintenanceState, journal, runID, metric string, changes []SuspectReevalChange) (map[int64]bool, error) {
	ids := make([]int64, len(changes))
	records := make([]int64, len(changes))
	qtys := make([]*float64, len(changes))
	olds := make([]string, len(changes))
	news := make([]string, len(changes))
	for i, c := range changes {
		ids[i], records[i], qtys[i], olds[i], news[i] = c.PointID, c.HealthRecordID, c.Qty, c.Old, c.New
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
		return nil, fmt.Errorf("apply quality changes: %w", err)
	}
	return s.recordSuspectReevalRows(ctx, tx, state, metric, rows)
}

// recordSuspectReevalRows reads (id, date, positive, new quality) rows of
// changed points and, in the same transaction, journals them through the
// sweep's own path (recordSuspectRowsTx) and clears the metric's cached
// values on those dates (clearQualityChangedCaches), so a date that lost its
// last contributing sample is rebuilt rather than kept. It returns the ids.
func (s *DB) recordSuspectReevalRows(ctx context.Context, tx pgx.Tx, state CacheMaintenanceState, metric string, rows pgx.Rows) (map[int64]bool, error) {
	defer rows.Close()
	var flagged, unflagged []suspectRow
	ids := map[int64]bool{}
	for rows.Next() {
		var r suspectRow
		var quality string
		if err := rows.Scan(&r.id, &r.date, &r.positive, &quality); err != nil {
			return nil, err
		}
		ids[r.id] = true
		if quality == "suspect" {
			flagged = append(flagged, r)
		} else {
			unflagged = append(unflagged, r)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	dates, projection, err := s.recordSuspectRowsTx(ctx, tx, state, metric, flagged, unflagged)
	if err != nil {
		return nil, fmt.Errorf("mark dirty dates: %w", err)
	}
	if len(dates) > 0 {
		unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
		if err := unit.clearQualityChangedCaches(ctx, dates, map[string][]string{metric: projection}); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// revertSuspectReeval undoes one run, metric by metric and month by month;
// the run may be applied or interrupted while applying (whatever committed
// is restored). A point is restored only while it still has the quality,
// quantity and receipt the run left; other points are reported as conflicts
// (or as deleted) and stay pending in the journal for a later revert.
func (s *DB) revertSuspectReeval(ctx context.Context, opts SuspectReevalOptions) (*SuspectReevalReport, error) {
	journal := pgx.Identifier{opts.JournalTable}.Sanitize()
	runs := pgx.Identifier{opts.JournalTable + "_runs"}.Sanitize()
	var installed bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL AND to_regclass($2) IS NOT NULL`, journal, runs).Scan(&installed); err != nil {
		return nil, err
	}
	if !installed {
		return nil, fmt.Errorf("journal %s does not exist", opts.JournalTable)
	}
	var status string
	if err := s.pool.QueryRow(ctx, `SELECT status FROM `+runs+` WHERE run_id=$1`, opts.RevertRun).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("unknown run id %q in journal %s", opts.RevertRun, opts.JournalTable)
		}
		return nil, err
	}
	report := &SuspectReevalReport{Apply: true, Revert: true, RunID: opts.RevertRun, RunStatus: status}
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
		var restored, pending, deleted int
		if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			state, err := lockCacheMaintenanceRow(ctx, tx)
			if err != nil {
				return err
			}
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
			ids, err := s.recordSuspectReevalRows(ctx, tx, state, u.metric, rows)
			restored = len(ids)
			return err
		}); err != nil {
			return report, fmt.Errorf("revert %s %s: %w", u.metric, u.month, err)
		}
		// Counted only once the month has committed.
		m.Applied += restored
		m.Deleted += deleted
		m.Conflicts += pending - deleted - restored
	}
	if _, err := s.pool.Exec(ctx, `UPDATE `+runs+` SET status='reverted', reverted_at=NOW() WHERE run_id=$1`, opts.RevertRun); err != nil {
		return report, fmt.Errorf("mark run reverted: %w", err)
	}
	return report, nil
}

// FormatSuspectReevalReport renders the report for the operator.
func FormatSuspectReevalReport(r *SuspectReevalReport) string {
	var b strings.Builder
	switch {
	case r.Revert:
		fmt.Fprintf(&b, "Suspect re-evaluation REVERT of run %s (was %s)\n", r.RunID, r.RunStatus)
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
