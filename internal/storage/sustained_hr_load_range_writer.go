package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// errSustainedCommitUnknown marks a chunk whose commit outcome is unknown. The
// range stops there instead of replaying it per date, so a replay cannot race a
// transaction that may still commit.
var errSustainedCommitUnknown = errors.New("sustained HR load chunk commit outcome unknown")

// errSustainedReleaseFailed marks a chunk whose SAVEPOINT could not be opened or
// RELEASE SAVEPOINT failed inside a caller's transaction. pgx leaves the parent
// transaction aborted, so nothing may be replayed in it: the owner of that
// transaction must roll it back.
var errSustainedReleaseFailed = errors.New("sustained HR load savepoint failed; parent transaction must be rolled back")

// errSustainedNeedsSimpleProtocol is returned before any work when the pool does
// not use the simple query protocol. REAL parity with the per-date writer depends
// on its text results and inlined parameters (see the "today" median).
var errSustainedNeedsSimpleProtocol = errors.New("sustained HR load range writer requires pgx.QueryExecModeSimpleProtocol")

// sustainedRangeFallbacks counts chunks that fell back to the per-date writer.
// Tests use it to prove a run completed on the batched path.
var sustainedRangeFallbacks atomic.Int64

// sustainedRangeChunks counts chunks committed as top-level transactions
// (durable); sustainedRangeChunksReleased counts chunks released as savepoints
// inside a caller's transaction, which become durable only when the owner's
// outer COMMIT succeeds. Tests use them to prove the batched path ran.
var sustainedRangeChunks, sustainedRangeChunksReleased atomic.Int64

// sustainedRangeChunkDates bounds one batched unit. The statement count per
// chunk is fixed, but with decision capture on the SQL text grows with data
// density: each baseline receipt carries its sample values (about 18 bytes per
// value; ~4,500 values per date on a dense profile), so the default of 128 dates
// keeps a chunk's largest statement near 9 MB (measured: ~8.6 MB largest and
// ~10.6 MB total at 128 dates, ~83 KB of SQL text per date, so ~69 MB largest at
// 1,024 dates; see TestSustainedRangeWriterSQLSize). A var only so tests can
// change it.
var sustainedRangeChunkDates = 128

// sustainedBaselineWindowDays is the rolling baseline window the per-date path
// passes to PersonalBaselineContext.
const sustainedBaselineWindowDays = 30

// upsertSustainedHRLoadRangeContext writes sustained_hr_load and stress_flags
// (and the decision receipts the per-date writer produces) for every date in
// [from, to] (inclusive, YYYY-MM-DD). The stored result for each date equals
// upsertSustainedHRLoadForDateContext.
//
// Dates are processed in chunks of sustainedRangeChunkDates, each in its own
// transaction (a savepoint when the caller already holds one), with a fixed
// number of statements per chunk. A chunk that is confirmed rolled back is
// replayed, with everything after it, through the per-date writer. An unknown
// commit outcome is fatal.
//
// Concurrency invariant: callers must hold the tenant cache mutex (cache
// maintenance and historical repair do). Like the per-date writer it runs under
// READ COMMITTED with no publication lock, so a concurrent writer of the same
// daily_scores rows is not supported and could be overwritten by older inputs.
func (s *DB) upsertSustainedHRLoadRangeContext(ctx context.Context, from, to string, loc *time.Location) error {
	if loc == nil {
		loc = time.UTC
	}
	if _, err := time.ParseInLocation(isoDate, from, loc); err != nil {
		return err
	}
	if _, err := time.ParseInLocation(isoDate, to, loc); err != nil {
		return err
	}
	if err := requireSustainedSimpleProtocol(s.pool); err != nil {
		return err
	}
	chunkFrom := from
	for chunkFrom <= to {
		if err := ctx.Err(); err != nil {
			return err
		}
		dates := make([]string, 0, sustainedRangeChunkDates)
		for d := chunkFrom; d <= to && len(dates) < sustainedRangeChunkDates; {
			dates = append(dates, d)
			next, err := addDay(d)
			if err != nil {
				return err
			}
			d = next
		}
		err := s.writeSustainedHRLoadChunk(ctx, dates, loc)
		if errors.Is(err, errSustainedCommitUnknown) || errors.Is(err, errSustainedReleaseFailed) || errors.Is(err, errSustainedNeedsSimpleProtocol) ||
			(err != nil && maintenanceFatalMarker(err)) { // incl. a failed journal or publication savepoint
			return fmt.Errorf("sustained HR load: chunk from %s: %w", chunkFrom, err)
		}
		if err != nil && s.maintenanceUnit && maintenanceMustPropagate(ctx, err) {
			// Inside a maintenance unit the runner owns the transaction and the
			// gate: a confirmed rollback goes up for the ladder, not into a
			// per-date replay in the same unit.
			return fmt.Errorf("sustained HR load: chunk from %s: %w", chunkFrom, err)
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			sustainedRangeFallbacks.Add(1)
			log.Printf("sustained HR load range writer fell back to per-date path from %s: %v", chunkFrom, err)
			for d := chunkFrom; d <= to; {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := s.replaySustainedDate(ctx, d, loc); err != nil {
					return err
				}
				next, err := addDay(d)
				if err != nil {
					return err
				}
				d = next
			}
			return nil
		}
		next, err := addDay(dates[len(dates)-1])
		if err != nil {
			return err
		}
		chunkFrom = next
	}
	return nil
}

func (s *DB) writeSustainedHRLoadChunk(ctx context.Context, dates []string, loc *time.Location) error {
	_, nested := s.pool.(*cacheTransaction)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		if nested {
			// A failed SAVEPOINT may leave the caller's transaction aborted.
			return fmt.Errorf("%w: %w", errSustainedReleaseFailed, err)
		}
		return err // nothing was sent
	}
	// A panic in the work must not leave the transaction open on a checked-out
	// connection: roll back (bounded) unless an explicit commit/rollback took over.
	settled := false
	defer func() {
		if !settled {
			_ = rollbackWithCleanupTimeout(ctx, tx)
		}
	}()
	// The pool's configured mode is not enough: a BeforeConnect hook may switch the
	// connection that actually runs this chunk. Check it before any statement.
	if perr := requireSustainedTxSimpleProtocol(tx); perr != nil {
		settled = true
		if rbErr := rollbackWithCleanupTimeout(ctx, tx); rbErr != nil {
			return fmt.Errorf("%w: rollback failed: %w (after: %w)", errSustainedCommitUnknown, rbErr, perr)
		}
		return perr
	}
	err = func() error {
		var pool storagePool
		if ct, ok := tx.(*cacheTransaction); ok {
			// A savepoint inherits the parent unit's context; bind every statement of
			// the chunk to the range context (the shorter deadline) instead.
			pool = &cacheTransaction{Tx: ct.Tx, ctx: ctx}
		} else {
			pool = &cacheTransaction{Tx: tx, ctx: ctx}
		}
		db := &DB{pool: pool, profileGraphSchema: s.profileGraphSchema}
		plan, err := db.sustainedRangeCompute(ctx, dates, loc)
		if err != nil {
			return err
		}
		return db.sustainedRangeWrite(ctx, plan)
	}()
	settled = true // every path below commits or rolls back explicitly
	if err != nil {
		// The chunk is only known to be gone once the rollback itself succeeds.
		if rbErr := rollbackWithCleanupTimeout(ctx, tx); rbErr != nil {
			return fmt.Errorf("%w: rollback failed: %w (after: %w)", errSustainedCommitUnknown, rbErr, err)
		}
		return err
	}
	if nested {
		// Inside a caller's transaction Commit is RELEASE SAVEPOINT. A failure
		// (including 40001/40P01) leaves the parent aborted: never replay here.
		// A work error above is different: ROLLBACK TO SAVEPOINT succeeded, the
		// parent is usable, and per-date replay is allowed. A released chunk is
		// durable only when the owner's outer COMMIT succeeds.
		if err := s.commitBriefingWrite(ctx, tx); err != nil {
			return fmt.Errorf("%w: %w", errSustainedReleaseFailed, err)
		}
		sustainedRangeChunksReleased.Add(1)
		return nil
	}
	if err := s.commitBriefingWrite(ctx, tx); err != nil {
		if commitKnownRolledBack(err) {
			return err // the transaction is known not to have committed
		}
		// Transport failure, 08007, 40003 or any other unclassified answer: the
		// outcome is unknown and a replay could overwrite a newer writer.
		return fmt.Errorf("%w: %w", errSustainedCommitUnknown, err)
	}
	sustainedRangeChunks.Add(1)
	return nil
}

// rangeWriterCleanupTimeout bounds ROLLBACK / ROLLBACK TO SAVEPOINT after a failed
// chunk. The cleanup context survives cancellation of the work context (so the
// rollback still runs after a deadline) but cannot stall the caller for long.
const rangeWriterCleanupTimeout = 10 * time.Second

// rollbackWithCleanupTimeout rolls tx back on an independent, finite context
// shared by the baseline and sustained range writers. A non-nil result means the
// rollback is unconfirmed, which callers must treat as fatal (never replay).
func rollbackWithCleanupTimeout(ctx context.Context, tx pgx.Tx) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rangeWriterCleanupTimeout)
	defer cancel()
	return tx.Rollback(cctx)
}

// commitKnownRolledBack (shared by the baseline and sustained range writers) reports whether a top-level COMMIT error guarantees
// the transaction rolled back: pgx's own commit-rollback answer, or a
// serialization failure / deadlock, which PostgreSQL only raises before committing.
func commitKnownRolledBack(err error) bool {
	if errors.Is(err, pgx.ErrTxCommitRollback) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "40001", "40P01":
			return true
		}
	}
	return false
}

// replaySustainedDate is the per-date fallback. Outside a caller's transaction
// every date gets its own transaction (the maintenance boundary), so a
// personal_baseline receipt can never commit without its date's write.
//
// Like the range writer, it requires the caller to hold the tenant cache mutex;
// a concurrent writer of the same rows is not supported.
func (s *DB) replaySustainedDate(ctx context.Context, date string, loc *time.Location) error {
	if ct, nested := s.pool.(*cacheTransaction); nested {
		// The caller owns the transaction (and its rollback).
		if err := requireSustainedTxSimpleProtocol(ct.Tx); err != nil {
			return err
		}
		_, err := s.upsertSustainedHRLoadForDateContext(ctx, date, loc)
		return err
	}
	// Own the transaction instead of runCacheTransaction, whose deferred rollback
	// ignores its error and uses an unbounded context.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	// A panic in the work must not leave the transaction open on a checked-out
	// connection: roll back (bounded) unless an explicit commit/rollback took over.
	settled := false
	defer func() {
		if !settled {
			_ = rollbackWithCleanupTimeout(ctx, tx)
		}
	}()
	err = func() error {
		// A new connection may differ from the chunk's: check it before any statement.
		if err := requireSustainedTxSimpleProtocol(tx); err != nil {
			return err
		}
		unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}, profileGraphSchema: s.profileGraphSchema}
		_, err := unit.upsertSustainedHRLoadForDateContext(ctx, date, loc)
		return err
	}()
	settled = true
	if err != nil {
		if rbErr := rollbackWithCleanupTimeout(ctx, tx); rbErr != nil {
			return fmt.Errorf("%w: replay of %s: rollback failed: %w (after: %w)", errSustainedCommitUnknown, date, rbErr, err)
		}
		return err
	}
	if err := s.commitBriefingWrite(ctx, tx); err != nil {
		if commitKnownRolledBack(err) {
			return err
		}
		return fmt.Errorf("%w: replay of %s: %w", errSustainedCommitUnknown, date, err)
	}
	return nil
}

// requireSustainedTxSimpleProtocol checks the connection that actually runs a
// transaction; a BeforeConnect hook can differ from the pool's configuration.
func requireSustainedTxSimpleProtocol(tx pgx.Tx) error {
	if c := tx.Conn(); c != nil && c.Config().DefaultQueryExecMode != pgx.QueryExecModeSimpleProtocol {
		return errSustainedNeedsSimpleProtocol
	}
	return nil
}

// requireSustainedSimpleProtocol fails loudly on a pool that is known not to use
// the simple protocol. The "today" medians and the stored REAL values reproduce
// the per-date writer's text results and inlined parameters; binary results
// widen REAL to float64 differently. A pool whose configuration cannot be
// inspected (test wrappers) is accepted.
func requireSustainedSimpleProtocol(pool storagePool) error {
	var mode pgx.QueryExecMode
	switch p := pool.(type) {
	case interface{ Config() *pgxpool.Config }:
		mode = p.Config().ConnConfig.DefaultQueryExecMode
	case interface{ Conn() *pgx.Conn }:
		mode = p.Conn().Config().DefaultQueryExecMode
	default:
		return nil
	}
	if mode != pgx.QueryExecModeSimpleProtocol {
		return errSustainedNeedsSimpleProtocol
	}
	return nil
}

// sustainedRangeDate carries one date through the batched pipeline.
type sustainedRangeDate struct {
	n          int
	date       string
	day        time.Time
	u          int // index of the date's own window in the union-days list
	start, end time.Time
	coverage   int
	gated      string
	warmup     bool
	bl         PersonalBaselineResult
	series     []HourlyHRStat
	hourZ      []float64
	chans      map[BaselineChannel]sustainedChannelShift
	res        SustainedHRLoadResult
}

type sustainedChannelShift struct {
	shift float64
	ok    bool
}

type sustainedAwakeWindow struct {
	start, end time.Time
	lo, hi     string
}

const sustainedDateLayout = "2006-01-02 15:04:05 -0700"

// sustainedRangeCompute reproduces ComputeSustainedHRLoadForDateContext for all
// dates with a fixed number of statements. Every SQL fragment that carries a
// formula (dbt macros, the hourly series and baseline estimators, the awake
// window and wake resolvers) is the one the per-date path uses.
func (db *DB) sustainedRangeCompute(ctx context.Context, dates []string, loc *time.Location) ([]*sustainedRangeDate, error) {
	plan, _, err := db.sustainedHRLoadCore(ctx, dates, loc, true)
	if err != nil {
		return nil, err
	}
	if err := db.sustainedRangeChannels(ctx, plan, loc); err != nil {
		return nil, err
	}
	if err := db.sustainedRangeNights(ctx, plan); err != nil {
		return nil, err
	}
	if err := db.sustainedRangeSignals(ctx, plan); err != nil {
		return nil, err
	}
	return plan, nil
}

// sustainedHRLoadCore is the HR part of sustainedRangeCompute: awake windows,
// coverage, the hr_awake baseline, the hourly series and the hourly z. With
// journal false it is read-only (no decision-journal writes); the unified grid
// uses it to cut the same series at every wall hour. It returns the plan and
// the union of awake windows (index p.u).
func (db *DB) sustainedHRLoadCore(ctx context.Context, dates []string, loc *time.Location, journal bool) ([]*sustainedRangeDate, []sustainedAwakeWindow, error) {
	if err := requireSustainedSimpleProtocol(db.pool); err != nil {
		return nil, nil, err
	}
	n := len(dates)
	plan := make([]*sustainedRangeDate, n)
	for i, date := range dates {
		d, err := time.ParseInLocation(isoDate, date, loc)
		if err != nil {
			return nil, nil, err
		}
		plan[i] = &sustainedRangeDate{n: i, date: date, day: d, u: i + sustainedBaselineWindowDays,
			chans: map[BaselineChannel]sustainedChannelShift{}}
	}

	// Awake windows for the baseline lookback and the chunk itself.
	first := localClock(plan[0].day, -sustainedBaselineWindowDays, 0, loc)
	union := make([]time.Time, n+sustainedBaselineWindowDays)
	for k := range union {
		union[k] = localClock(first, k, 0, loc)
	}
	for _, p := range plan {
		if union[p.u].Format(isoDate) != p.date {
			return nil, nil, fmt.Errorf("union day %d is %s, want %s", p.u, union[p.u].Format(isoDate), p.date)
		}
	}
	wakes, err := db.WakeTimesForDatesContext(ctx, union, loc)
	if err != nil {
		return nil, nil, err
	}
	if len(wakes) != len(union) {
		return nil, nil, fmt.Errorf("resolved %d of %d wake times", len(wakes), len(union))
	}
	windows := make([]sustainedAwakeWindow, len(union))
	for k, day := range union {
		start, end := resolveAwakeBounds(day, wakes[k].WakeHour, wakes[k].OnsetHour, loc)
		windows[k] = sustainedAwakeWindow{start: start, end: end,
			lo: start.In(loc).Format(sustainedDateLayout), hi: end.In(loc).Format(sustainedDateLayout)}
	}
	for _, p := range plan {
		p.start, p.end = windows[p.u].start, windows[p.u].end
	}

	if err := db.sustainedRangeCoverage(ctx, plan, windows); err != nil {
		return nil, nil, err
	}
	var covered []*sustainedRangeDate
	for _, p := range plan {
		if p.coverage < health.MinHRCoverageHours {
			p.gated = "stale_stress"
			if time.Now().In(loc).Before(p.end) {
				p.gated = "data_accruing"
			}
			continue
		}
		covered = append(covered, p)
	}

	if len(covered) > 0 {
		if err := db.sustainedRangeAwakeBaselines(ctx, covered, windows, loc, journal); err != nil {
			return nil, nil, err
		}
		var withBaseline []*sustainedRangeDate
		for _, p := range covered {
			if p.gated == "" {
				withBaseline = append(withBaseline, p)
			}
		}
		if err := db.sustainedRangeSeries(ctx, withBaseline, loc); err != nil {
			return nil, nil, err
		}
	}
	if err := db.sustainedRangeStress(ctx, plan); err != nil {
		return nil, nil, err
	}
	return plan, windows, nil
}

// sustainedRangeCoverage is HRCoverageHoursContext for every date.
func (db *DB) sustainedRangeCoverage(ctx context.Context, plan []*sustainedRangeDate, windows []sustainedAwakeWindow) error {
	ns := make([]int32, len(plan))
	los := make([]string, len(plan))
	his := make([]string, len(plan))
	for i, p := range plan {
		ns[i], los[i], his[i] = int32(p.n), windows[p.u].lo, windows[p.u].hi
	}
	rows, err := db.pool.Query(ctx, `
		SELECT w.n, c.hours
		  FROM unnest($1::int[], $2::text[], $3::text[]) AS w(n, lo, hi)
		 CROSS JOIN LATERAL (
		       SELECT COUNT(DISTINCT SUBSTRING(s.date, 1, 13)) AS hours
		         FROM (SELECT p.date FROM metric_points p
		                WHERE p.metric_name = 'heart_rate'
		                  AND p.quality = 'ok'
		                  AND p.date >= w.lo
		                  AND p.date <  w.hi
		               OFFSET 0) s) c
		 ORDER BY w.n`, ns, los, his)
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var n int32
		var hours int64
		if err := rows.Scan(&n, &hours); err != nil {
			return err
		}
		if int(n) != seen || seen >= len(plan) {
			return fmt.Errorf("unexpected coverage row %d after %d", n, seen)
		}
		plan[n].coverage = int(hours)
		seen++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if seen != len(plan) {
		return fmt.Errorf("returned %d of %d coverage rows", seen, len(plan))
	}
	return nil
}

// sustainedStat is the first statement of evaluatePersonalBaseline for one
// (date, channel).
type sustainedStat struct {
	n         int
	median    *float64
	sd        *float64
	clocks    []string
	nullValue bool
	values    string // jsonb text, only when the journal is on
	today     *float64
	todayNull bool
}

// sustainedStatsBody is the sample/statistics chain of evaluatePersonalBaseline
// (personal_baseline.go) wrapped for one lateral row; source supplies
// source_samples(value, clock). Keep it in lockstep with that function.
func sustainedStatsBody(source string, journal bool) string {
	values := "null::text"
	if journal {
		values = `(select coalesce(jsonb_agg(value order by value),'[]')::text from samples)`
	}
	return `with source_samples(value, clock) as (` + source + `),
		samples as materialized (
			select value::float8, clock from source_samples
			where value > '-Infinity'::float8 and value < 'Infinity'::float8
		), stats as (` + dbtmetrics.PersonalBaselineStatsSQL + `),
		clock_candidates as (
			select max(clock collate "C") as clock from samples
			group by case
				when clock ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2} ([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.][0-9]+)? [+-][0-9]{4}$'
				     and pg_input_is_valid(clock, 'timestamp with time zone')
				then right(clock, 5) || ':' || length(clock)::text
				else clock end
		)
		select sample_count, median, sd, array(select clock from clock_candidates) as clocks,
		       exists(select from source_samples where value is null) as null_value,
		       ` + values + ` as vals
		  from stats`
}

type sustainedBaselineOutcome struct {
	result   PersonalBaselineResult
	eligible bool
}

// sustainedSolveBaselines is the second statement of evaluatePersonalBaseline
// (summary -> dbt result macro -> optional receipt) for many cases at once.
func (db *DB) sustainedSolveBaselines(ctx context.Context, journal bool, channels []BaselineChannel, anchors []string, asOfs []time.Time, stats []sustainedStat, loc *time.Location) ([]sustainedBaselineOutcome, error) {
	k := len(stats)
	ns := make([]int32, k)
	chans := make([]string, k)
	counts := make([]int64, k)
	ages := make([]*int64, k)
	vals := make([]string, k)
	for i, st := range stats {
		if st.nullValue {
			// Legacy point adapters scan into float64 and surface a NULL input as an error.
			return nil, errors.New("personal baseline: null sample value")
		}
		var newest time.Time
		for _, raw := range st.clocks {
			if ts := parseBaselineSampleTS(raw, loc); ts.After(newest) {
				newest = ts
			}
		}
		if !newest.IsZero() {
			ns := asOfs[i].Sub(newest).Nanoseconds()
			ages[i] = &ns
		}
		ns[i], chans[i], counts[i], vals[i] = int32(i), string(channels[i]), int64(st.n), st.values
	}
	medians := make([]*float64, k)
	sds := make([]*float64, k)
	for i, st := range stats {
		medians[i], sds[i] = st.median, st.sd
	}
	query := `with inputs as (
		select i.n, i.channel::text as channel, i.sample_count::bigint as sample_count,
		       i.median::float8 as median, i.sd::float8 as sd, i.age_ns::bigint as age_ns,
		       i.anchor::text as anchor, i.vals
		  from unnest($1::int[], $2::text[], $3::bigint[], $4::float8[], $5::float8[], $6::bigint[], $7::text[], $8::text[])
		       as i(n, channel, sample_count, median, sd, age_ns, anchor, vals)
	), solved as (
		select i.n, r.* from inputs i cross join lateral (
			with summary(channel,sample_count,median,sd,age_ns) as (
				values (i.channel, i.sample_count, i.median, i.sd, i.age_ns)),
			solved as (` + dbtmetrics.PersonalBaselineResultSQL + `)
			select solved.*, to_jsonb(solved) as packet_result from solved) r
	)`
	args := []any{ns, chans, counts, medians, sds, ages, anchors, vals}
	if journal {
		query += `, decision_packets as (
			select 'personal_baseline'::text as metric,concat_ws('/',i.anchor,i.channel,$9::int) as decision_key,
			  1 as formula_version,jsonb_build_object('channel',i.channel,'anchor',i.anchor,'zone',$10::text,
			    'window_days',$9::int,'values',i.vals::jsonb,'age_ns',i.age_ns::bigint) as inputs,
			  s.packet_result as result
			from solved s join inputs i using (n)
		)` + decisionJournalInsertSQL
		args = append(args, sustainedBaselineWindowDays, loc.String())
	}
	rows, err := db.pool.Query(ctx, query+` select n, sample_count, age_ns, state, eligible, baseline_median, mad_sd from solved order by n`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]sustainedBaselineOutcome, 0, k)
	for rows.Next() {
		var n int32
		var o sustainedBaselineOutcome
		var count int64
		var age *int64
		var median, sd *float64
		if err := rows.Scan(&n, &count, &age, &o.result.State, &o.eligible, &median, &sd); err != nil {
			return nil, err
		}
		if int(n) != len(out) {
			return nil, fmt.Errorf("unexpected baseline row %d after %d", n, len(out))
		}
		o.result.SampleCount = int(count)
		if age != nil {
			o.result.NewestAge = time.Duration(*age)
		}
		if o.eligible {
			if median == nil || sd == nil {
				return nil, errors.New("eligible baseline without median")
			}
			o.result.Median, o.result.MADSD = *median, *sd
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) != k {
		return nil, fmt.Errorf("returned %d of %d baselines", len(out), k)
	}
	return out, nil
}

func scanSustainedStats(rows pgx.Rows, k int, journal, today bool) ([]sustainedStat, error) {
	defer rows.Close()
	out := make([]sustainedStat, 0, k)
	for rows.Next() {
		var n int32
		var count int64
		var st sustainedStat
		var vals *string
		dest := []any{&n, &count, &st.median, &st.sd, &st.clocks, &st.nullValue, &vals}
		if today {
			dest = append(dest, &st.today, &st.todayNull)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		if int(n) != len(out) {
			return nil, fmt.Errorf("unexpected statistics row %d after %d", n, len(out))
		}
		st.n = int(count)
		if journal {
			if vals == nil {
				return nil, errors.New("missing journal values")
			}
			st.values = *vals
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) != k {
		return nil, fmt.Errorf("returned %d of %d statistics rows", len(out), k)
	}
	return out, nil
}

// sustainedRangeAwakeBaselines runs PersonalBaselineContext(hr_awake, 30) for
// the covered dates. hrAwakeBaselineSQL builds hourly values from the 5-minute
// buckets of the prior 30 awake windows grouped over all windows together, one
// row per point id; the batched form builds the bucket medians once per window
// for hours only one window reaches, and rebuilds the hours that several windows
// reach from their distinct points (a median does not compose across windows),
// so overlapping windows still merge as in the per-date statement.
func (db *DB) sustainedRangeAwakeBaselines(ctx context.Context, covered []*sustainedRangeDate, windows []sustainedAwakeWindow, loc *time.Location, capture bool) error {
	var idx []int32
	var los, his []string
	for k, w := range windows {
		if !w.end.After(w.start) {
			continue // skipped by baselineSource
		}
		idx, los, his = append(idx, int32(k)), append(los, w.lo), append(his, w.hi)
	}
	cn := make([]int32, len(covered))
	cu := make([]int32, len(covered))
	channels := make([]BaselineChannel, len(covered))
	anchors := make([]string, len(covered))
	asOfs := make([]time.Time, len(covered))
	for i, p := range covered {
		cn[i], cu[i], channels[i], anchors[i], asOfs[i] = int32(i), int32(p.u), ChannelHRAwake, p.date, p.day
	}
	read := func(db *DB, journal bool) ([]sustainedBaselineOutcome, error) {
		lookback := strconv.Itoa(sustainedBaselineWindowDays)
		query := `
	WITH wins AS (
	    SELECT w.idx, w.lo, w.hi FROM unnest($1::int[], $2::text[], $3::text[]) AS w(idx, lo, hi)
	), ts_samples AS (
	    SELECT w.idx, p.id, p.date::timestamptz AS ts, p.qty, p.date AS clock
	      FROM wins w
	      CROSS JOIN LATERAL (
	        SELECT p.id, p.date, p.qty FROM metric_points p
	         WHERE p.metric_name = 'heart_rate'
	           AND p.date >= w.lo AND p.date < w.hi
	           AND p.quality = 'ok'
	           AND pg_input_is_valid(p.date, 'timestamp with time zone')
	        OFFSET 0) p
	), minute_cells AS (
	    SELECT idx, date_trunc('minute', ts) AS minute,
	           percentile_cont(0.5) WITHIN GROUP (ORDER BY qty) AS minute_value,
	           MAX(clock COLLATE "C") AS clock
	      FROM ts_samples
	     GROUP BY 1, 2
	), five_min AS (
	    SELECT idx, date_trunc('hour', minute) AS hour_bucket,
	           date_trunc('hour', minute)
	               + (FLOOR(EXTRACT(MINUTE FROM minute) / 5) * INTERVAL '5 minutes') AS bucket5,
	           percentile_cont(0.5) WITHIN GROUP (ORDER BY minute_value) AS bucket_value,
	           MAX(clock COLLATE "C") AS clock
	      FROM minute_cells
	     GROUP BY 1, 2, 3
	), cases AS (
	    SELECT c.n, c.u FROM unnest($4::int[], $5::int[]) AS c(n, u)
	), multi AS (
	    -- hours that more than one window reaches (overlapping windows) merge at 5-minute level
	    SELECT hour_bucket FROM five_min GROUP BY hour_bucket HAVING COUNT(DISTINCT idx) > 1
	), single_hourly AS (
	    SELECT c.n, h.value, h.clock
	      FROM (SELECT idx, percentile_cont(0.5) WITHIN GROUP (ORDER BY bucket_value) AS value,
	                   MAX(clock COLLATE "C") AS clock
	              FROM five_min
	             WHERE hour_bucket NOT IN (SELECT hour_bucket FROM multi)
	             GROUP BY idx, hour_bucket
	            HAVING COUNT(*) >= ` + strconv.Itoa(MinBucketsPerHour) + `) h
	      CROSS JOIN LATERAL generate_series(h.idx + 1, h.idx + ` + lookback + `) AS g(u)
	      JOIN cases c ON c.u = g.u
	), merged_points AS (
	    -- one row per (case, point): a point that two reaching windows both cover counts once
	    SELECT DISTINCT c.n, s.id, s.ts, s.qty, s.clock
	      FROM ts_samples s
	      CROSS JOIN LATERAL generate_series(s.idx + 1, s.idx + ` + lookback + `) AS g(u)
	      JOIN cases c ON c.u = g.u
	     WHERE date_trunc('hour', s.ts) IN (SELECT hour_bucket FROM multi)
	), merged_minutes AS (
	    SELECT n, date_trunc('minute', ts) AS minute,
	           percentile_cont(0.5) WITHIN GROUP (ORDER BY qty) AS minute_value,
	           MAX(clock COLLATE "C") AS clock
	      FROM merged_points
	     GROUP BY 1, 2
	), merged AS (
	    SELECT n, date_trunc('hour', minute) AS hour_bucket,
	           date_trunc('hour', minute)
	               + (FLOOR(EXTRACT(MINUTE FROM minute) / 5) * INTERVAL '5 minutes') AS bucket5,
	           percentile_cont(0.5) WITHIN GROUP (ORDER BY minute_value) AS bucket_value,
	           MAX(clock COLLATE "C") AS clock
	      FROM merged_minutes
	     GROUP BY 1, 2, 3
	), hourly AS (
	    SELECT n, value, clock FROM single_hourly
	    UNION ALL
	    SELECT n, percentile_cont(0.5) WITHIN GROUP (ORDER BY bucket_value) AS value,
	           MAX(clock COLLATE "C") AS clock
	      FROM merged
	     GROUP BY n, hour_bucket
	    HAVING COUNT(*) >= ` + strconv.Itoa(MinBucketsPerHour) + `
	), per_case AS (
	    SELECT n, array_agg(value) AS vals, array_agg(clock) AS clocks FROM hourly GROUP BY n
	)
	SELECT c.n, r.sample_count, r.median, r.sd, r.clocks, r.null_value, r.vals
	  FROM cases c
	  LEFT JOIN per_case a ON a.n = c.n
	 CROSS JOIN LATERAL (` + sustainedStatsBody(
			`select u.value, u.clock from unnest(coalesce(a.vals, '{}'::float8[]), coalesce(a.clocks, '{}'::text[])) as u(value, clock)`, journal) + `) r
	 ORDER BY c.n`
		rows, err := db.pool.Query(ctx, query, idx, los, his, cn, cu)
		if err != nil {
			return nil, err
		}
		stats, err := scanSustainedStats(rows, len(covered), journal, false)
		if err != nil {
			return nil, err
		}
		return db.sustainedSolveBaselines(ctx, journal, channels, anchors, asOfs, stats, loc)
	}
	var outcomes []sustainedBaselineOutcome
	var err error
	if capture {
		outcomes, err = withStrictDecisionJournal(ctx, db, read)
	} else {
		// Read-only: the same statements without the journal (grid cut of the series).
		outcomes, err = read(db, false)
	}
	if err != nil {
		return err
	}
	for i, p := range covered {
		o := outcomes[i]
		if !o.eligible {
			p.gated = "stale_stress"
			continue
		}
		p.bl = o.result
		if o.result.State == CalibrationWarmup {
			p.warmup = true
		}
	}
	return nil
}

// sustainedRangeSeries is HourlyHRSeriesForAwakeWindowContext for every date
// that reached the series step.
func (db *DB) sustainedRangeSeries(ctx context.Context, dates []*sustainedRangeDate, loc *time.Location) error {
	if len(dates) == 0 {
		return nil
	}
	var ns []int32
	var los, his []string
	byN := map[int32]*sustainedRangeDate{}
	for _, p := range dates {
		if !p.end.After(p.start) {
			p.series = []HourlyHRStat{}
			continue
		}
		byN[int32(p.n)] = p
		ns = append(ns, int32(p.n))
		los = append(los, p.start.In(loc).Format(sustainedDateLayout))
		his = append(his, p.end.In(loc).Format(sustainedDateLayout))
	}
	stats := map[int32]map[time.Time]HourlyHRStat{}
	if len(ns) > 0 {
		rows, err := db.pool.Query(ctx, `
		WITH wins AS (
		    SELECT w.n, w.lo, w.hi FROM unnest($1::int[], $2::text[], $3::text[]) AS w(n, lo, hi)
		), ts_samples AS (
		    SELECT w.n, p.date::timestamptz AS ts, p.qty
		      FROM wins w
		     CROSS JOIN LATERAL (
		        SELECT p.date, p.qty FROM metric_points p
		         WHERE p.metric_name = 'heart_rate'
		           AND p.quality = 'ok'
		           AND p.date >= w.lo
		           AND p.date <  w.hi
		        OFFSET 0) p
		), minute_cells AS (
		    SELECT n, date_trunc('minute', ts) AS minute,
		        percentile_cont(0.5) WITHIN GROUP (ORDER BY qty) AS minute_value,
		        COUNT(*) AS minute_samples
		      FROM ts_samples
		     GROUP BY 1, 2
		), five_min AS (
		    SELECT n,
		        date_trunc('hour', minute) AS hour_bucket,
		        date_trunc('hour', minute)
		            + (FLOOR(EXTRACT(MINUTE FROM minute) / 5) * INTERVAL '5 minutes') AS bucket5,
		        percentile_cont(0.5) WITHIN GROUP (ORDER BY minute_value) AS bucket_value,
		        SUM(minute_samples) AS bucket_samples
		      FROM minute_cells
		     GROUP BY 1, 2, 3
		)
		SELECT n, hour_bucket,
		    percentile_cont(0.5) WITHIN GROUP (ORDER BY bucket_value) AS hour_value,
		    COUNT(*) AS buckets_5min,
		    SUM(bucket_samples)::INT AS sample_count
		  FROM five_min
		 GROUP BY n, hour_bucket
		 ORDER BY n, hour_bucket`, ns, los, his)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n int32
			var hour time.Time
			var med float64
			var buckets, samples int
			if err := rows.Scan(&n, &hour, &med, &buckets, &samples); err != nil {
				return err
			}
			hour = hour.In(loc).Truncate(time.Hour)
			if stats[n] == nil {
				stats[n] = map[time.Time]HourlyHRStat{}
			}
			stats[n][hour] = HourlyHRStat{Hour: hour, Median5minMinHR: med, SampleCount: samples,
				Buckets5Min: buckets, CoverageOK: buckets >= MinBucketsPerHour}
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	for n, p := range byN {
		slots := emitHourSlots(p.start, p.end, loc)
		out := make([]HourlyHRStat, 0, len(slots))
		for _, slot := range slots {
			if got, ok := stats[n][slot]; ok {
				out = append(out, got)
				continue
			}
			out = append(out, HourlyHRStat{Hour: slot, CoverageOK: false})
		}
		p.series = out
	}
	for _, p := range dates {
		if len(p.series) == 0 {
			p.gated = "stale_stress"
		}
	}
	return nil
}

// sustainedRangeStress evaluates hourlyStressSeriesSQL for every date with a
// series, plus the live energy z-threshold.
func (db *DB) sustainedRangeStress(ctx context.Context, plan []*sustainedRangeDate) error {
	var ns, pos []int32
	var hrs, baselines, sds []float64
	var cov []bool
	var scored []*sustainedRangeDate
	for _, p := range plan {
		if p.gated != "" {
			continue
		}
		scored = append(scored, p)
		for i, h := range p.series {
			ns, pos = append(ns, int32(p.n)), append(pos, int32(i+1))
			hrs, cov = append(hrs, h.Median5minMinHR), append(cov, h.CoverageOK)
			baselines, sds = append(baselines, p.bl.Median), append(sds, p.bl.MADSD)
		}
	}
	if len(scored) == 0 {
		return nil
	}
	rows, err := db.pool.Query(ctx, `with hours as (
    select o.n, o.hour_hr, o.coverage_ok, o.position, o.baseline::float8 as baseline, o.sd::float8 as sd
    from unnest($1::int[], $2::int[], $3::float8[], $4::bool[], $5::float8[], $6::float8[])
         o(n, position, hour_hr, coverage_ok, baseline, sd)
), scored as (`+dbtmetrics.HourlyStressSQL+`)
select n, array_agg(coalesce(hour_z,'NaN'::float8) order by position),
       coalesce(sum(overshoot order by position),0) from scored group by n order by n`, ns, pos, hrs, cov, baselines, sds)
	if err != nil {
		return err
	}
	defer rows.Close()
	byN := map[int32]*sustainedRangeDate{}
	for _, p := range scored {
		byN[int32(p.n)] = p
	}
	seen := 0
	for rows.Next() {
		var n int32
		var hourZ []float64
		var overshoot float64
		if err := rows.Scan(&n, &hourZ, &overshoot); err != nil {
			return err
		}
		p := byN[n]
		if p == nil || p.hourZ != nil {
			return fmt.Errorf("unexpected hourly stress row %d", n)
		}
		p.hourZ, p.res.HROvershootBpmHours = hourZ, overshoot
		seen++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if seen != len(scored) {
		return fmt.Errorf("returned %d of %d hourly stress rows", seen, len(scored))
	}
	return nil
}

var sustainedShiftChannels = []BaselineChannel{ChannelTemp, ChannelResp}

const (
	sustainedNightHR  BaselineChannel = "night_hr"
	sustainedNightHRV BaselineChannel = "night_hrv"
)

// sustainedRangeNights is nightStressShifts for every date: one night-series load for the range.
func (db *DB) sustainedRangeNights(ctx context.Context, plan []*sustainedRangeDate) error {
	if len(plan) == 0 {
		return nil
	}
	lo, hi := plan[0].date, plan[0].date
	for _, p := range plan {
		lo, hi = min(lo, p.date), max(hi, p.date)
	}
	nights, err := db.NightSeriesContext(ctx, subtractDays(lo, nightSeriesLookbackDays), hi)
	if err != nil {
		return err
	}
	for _, p := range plan {
		rhr, rhrOK, drop, dropOK := nightStressShifts(nights, p.date)
		p.chans[sustainedNightHR] = sustainedChannelShift{shift: rhr, ok: rhrOK}
		p.chans[sustainedNightHRV] = sustainedChannelShift{shift: -drop, ok: dropOK}
	}
	return nil
}

// sustainedRangeChannels is channelShiftContext for the HRV, temperature,
// respiratory and overnight-HR channels of every date: baseline statistics and
// the day's median in one statement per channel, then one solve statement.
func (db *DB) sustainedRangeChannels(ctx context.Context, plan []*sustainedRangeDate, loc *time.Location) error {
	k := len(plan)
	todayAll := map[BaselineChannel][]sustainedStat{}
	_, err := withStrictDecisionJournal(ctx, db, func(db *DB, journal bool) (struct{}, error) {
		var all []sustainedStat
		var channels []BaselineChannel
		var anchors []string
		var asOfs []time.Time
		for _, ch := range sustainedShiftChannels {
			var ns []int32
			var los, his, tlos, this []string
			var src string
			for _, p := range plan {
				bFrom, bUntil := channelBaselineWindow(ch, p.day, sustainedBaselineWindowDays, loc)
				sql, lo, hi := baselineSampleSource(ch, bFrom, bUntil, loc)
				tFrom, tUntil := channelTodayWindow(ch, p.day, loc)
				_, tlo, thi := baselineSampleSource(ch, tFrom, tUntil, loc)
				src = sql
				ns, los, his = append(ns, int32(p.n)), append(los, lo), append(his, hi)
				tlos, this = append(tlos, tlo), append(this, thi)
			}
			baselineSrc := strings.NewReplacer("$1", "c.lo", "$2", "c.hi").Replace(src)
			todaySrc := strings.NewReplacer("$1", "c.tlo", "$2", "c.thi").Replace(src)
			rows, err := db.pool.Query(ctx, `
			SELECT c.n, r.sample_count, r.median, r.sd, r.clocks, r.null_value, r.vals, t.today, t.today_null
			  FROM unnest($1::int[], $2::text[], $3::text[], $4::text[], $5::text[]) AS c(n, lo, hi, tlo, thi)
			 CROSS JOIN LATERAL (`+sustainedStatsBody(baselineSrc, journal)+`) r
			 CROSS JOIN LATERAL (
			       with t(value, clock) as (`+todaySrc+`)
			       select (select percentile_cont(0.5) within group (order by tv.value) from t
			                cross join lateral (select value::text::float8 as value) tv
			                where tv.value > '-Infinity'::float8 and tv.value < 'Infinity'::float8) as today,
			              exists(select from t where value is null) as today_null) t
			 ORDER BY c.n`, ns, los, his, tlos, this)
			if err != nil {
				return struct{}{}, err
			}
			stats, err := scanSustainedStats(rows, k, journal, true)
			if err != nil {
				return struct{}{}, err
			}
			todayAll[ch] = stats
			for i, p := range plan {
				all = append(all, stats[i])
				channels, anchors, asOfs = append(channels, ch), append(anchors, p.date), append(asOfs, p.day)
			}
		}
		outcomes, err := db.sustainedSolveBaselines(ctx, journal, channels, anchors, asOfs, all, loc)
		if err != nil {
			return struct{}{}, err
		}
		for ci, ch := range sustainedShiftChannels {
			for i, p := range plan {
				o, st := outcomes[ci*k+i], todayAll[ch][i]
				var shift sustainedChannelShift
				if o.eligible {
					if st.todayNull {
						return struct{}{}, errors.New("channel sample: null value")
					}
					if st.today != nil && o.result.MADSD > 0 {
						shift = sustainedChannelShift{shift: (*st.today - o.result.Median) / o.result.MADSD, ok: true}
					}
				}
				p.chans[ch] = shift
			}
		}
		return struct{}{}, nil
	})
	return err
}

// sustainedRangeSignals reads the live energy.z_threshold, evaluates the dbt
// stress signals for every date and assembles each date's result exactly as
// ComputeSustainedHRLoadForDateContext does.
func (db *DB) sustainedRangeSignals(ctx context.Context, plan []*sustainedRangeDate) error {
	var threshold float64
	scored := false
	for _, p := range plan {
		if p.gated == "" {
			scored = true
		}
	}
	if scored {
		var err error
		if threshold, err = db.energyZThresholdContext(ctx); err != nil {
			return err
		}
	}
	n := len(plan)
	ids := make([]int32, n)
	thresholds := make([]float64, n)
	temps, resps, drops, rhrs, dayHRs := make([]*float64, n), make([]*float64, n), make([]*float64, n), make([]*float64, n), make([]*float64, n)
	var zn, zp []int32
	var zv []float64
	for i, p := range plan {
		ids[i] = int32(p.n)
		hourZ := p.hourZ
		if p.gated == "" {
			thresholds[i] = threshold
			for j, z := range hourZ {
				zn, zp, zv = append(zn, int32(p.n)), append(zp, int32(j+1)), append(zv, z)
			}
		} else {
			hourZ = nil
		}
		tc, rc, hc, oc := p.chans[ChannelTemp], p.chans[ChannelResp], p.chans[sustainedNightHRV], p.chans[sustainedNightHR]
		dayHR, dayHROK := meanFiniteHourZ(hourZ)
		temps[i] = availableStressShift(tc.shift, tc.ok)
		resps[i] = availableStressShift(rc.shift, rc.ok)
		drops[i] = availableStressShift(-hc.shift, hc.ok)
		rhrs[i] = availableStressShift(oc.shift, oc.ok)
		dayHRs[i] = availableStressShift(dayHR, dayHROK)
	}
	rows, err := db.pool.Query(ctx, `with series as (
		select t.n, array_agg(t.z order by t.p) as hour_z
		  from unnest($1::int[], $2::int[], $3::float8[]) as t(n, p, z) group by t.n
	), inputs as (
		select u.n, s.hour_z, u.threshold, u.temp, u.resp, u.hrv_drop, u.rhr, u.day_hr
		  from unnest($4::int[], $5::float8[], $6::float8[], $7::float8[], $8::float8[], $9::float8[], $10::float8[])
		       as u(n, threshold, temp, resp, hrv_drop, rhr, day_hr)
		  left join series s on s.n = u.n
	) `+dbtmetrics.BriefingStressSignalsBatchSQL("inputs")+` order by i.n`,
		zn, zp, zv, ids, thresholds, temps, resps, drops, rhrs, dayHRs)
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var id int32
		var load *float64
		var signals []string
		if err := rows.Scan(&id, &load, &signals); err != nil {
			return err
		}
		if int(id) != seen {
			return fmt.Errorf("unexpected signal row %d after %d", id, seen)
		}
		p := plan[id]
		seen++
		var in = &stressSignalInputs{hourZ: p.hourZ, threshold: thresholds[id], temp: temps[id], resp: resps[id],
			drop: drops[id], rhr: rhrs[id], dayHR: dayHRs[id]}
		res := &p.res
		res.Flags = []string{}
		if p.warmup {
			res.Flags = append(res.Flags, "calibration_warmup")
		}
		if p.gated != "" {
			res.Gated = true
			res.Flags = append(res.Flags, p.gated)
			in.hourZ, in.threshold = nil, 0
			res.Flags = append(res.Flags, currentStressFlags(signals)...)
			res.signalInputs = in
			continue
		}
		if load != nil {
			res.SustainedHRLoadZ = *load
		} else {
			res.loadUnmeasured = true
		}
		flagsBefore := len(res.Flags) // signal flags are appended below, as applyStressSignals does
		res.Flags = append(res.Flags, currentStressFlags(signals)...)
		res.signalInputs = in
		if res.loadUnmeasured {
			res.Gated = true
			res.Flags = slices.Insert(res.Flags, flagsBefore, "stale_stress")
		}
		in.series, in.baseline, in.baselineSD = p.series, p.bl.Median, p.bl.MADSD
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if seen != n {
		return fmt.Errorf("returned %d of %d signal rows", seen, n)
	}
	return nil
}

// sustainedWriteSQL mirrors writeSustainedHRLoadRowContext's UPDATE for many
// dates. The load is sent as shortest-decimal text and cast straight to real. The
// per-date statement inlines the float64 as quoted decimal text that PostgreSQL
// parses directly as real; a float8->real or numeric->real cast of the same
// value can round midpoints between two reals differently.
func sustainedWriteSQL(receipts bool) string {
	query := `with series as (
		select t.n, array_agg(t.z order by t.p) as hour_z
		  from unnest($9::int[], $10::int[], $11::float8[]) as t(n, p, z) group by t.n
	), hours as (
		select t.n, array_agg(t.ts order by t.p) as starts, array_agg(t.hr order by t.p) as hrs,
		       array_agg(t.covered order by t.p) as covered
		  from unnest($12::int[], $13::int[], $14::timestamptz[], $15::float8[], $16::bool[]) as t(n, p, ts, hr, covered) group by t.n
	), input as (
		select u.n, u.dt, u.gated, u.ld::real as ld,
		       array(select jsonb_array_elements_text(u.flags::jsonb)) as flags,
		       s.hour_z, u.threshold, u.tmp, u.rsp, v.drp, v.rhr, v.day_hr,
		       h.starts, h.hrs, h.covered, v.baseline, v.sd
		  from unnest($1::int[], $2::text[], $3::bool[], $4::text[], $5::text[], $6::float8[], $7::float8[], $8::float8[])
		       as u(n, dt, gated, ld, flags, threshold, tmp, rsp)
		  join unnest($17::int[], $18::float8[], $19::float8[], $20::float8[], $21::float8[], $22::float8[]) as v(n, drp, rhr, day_hr, baseline, sd) using (n)
		  left join series s on s.n = u.n
		  left join hours h on h.n = u.n
	), saved as (
		update daily_scores d set
		  sustained_hr_load = case when i.gated then null::real else coalesce(i.ld, d.sustained_hr_load) end,
		  stress_flags = i.flags
		from input i where d.date = i.dt
		returning d.date, d.sustained_hr_load
	)`
	if receipts {
		query += `, decision_packets as (
			select 'stress_signals'::text metric,saved.date decision_key,4 formula_version,
			jsonb_build_object('hour_z',i.hour_z,'z_threshold',i.threshold,
			 'temp',i.tmp,'resp',i.rsp,'drop',i.drp,'rhr',i.rhr,'day_hr',i.day_hr) || case when i.starts is null then '{}'::jsonb
			    else jsonb_build_object('stress_hours',(select jsonb_agg(jsonb_build_object(
			        'hour_start',h.start_at,'hour_hr',h.hr,'coverage_ok',h.covered,
			        'baseline',i.baseline,'sd',i.sd) order by h.ord)
			        from unnest(i.starts,i.hrs,i.covered) with ordinality
			        h(start_at,hr,covered,ord))) end inputs,
			jsonb_build_object('load',saved.sustained_hr_load,'flags',i.flags) result
			from saved join input i on i.dt = saved.date
		)` + decisionJournalInsertSQL
	}
	return query + " select count(*) from saved"
}

// sustainedRangeWrite is writeSustainedHRLoadRowContext for every date. Dates
// whose per-date write is journaled (more than 25 hourly values keep the plain
// write) share one statement that also publishes their stress_signals receipts.
func (db *DB) sustainedRangeWrite(ctx context.Context, plan []*sustainedRangeDate) error {
	var journaled, plain []*sustainedRangeDate
	for _, p := range plan {
		if in := p.res.signalInputs; in == nil || len(in.hourZ) > 25 {
			plain = append(plain, p)
		} else {
			journaled = append(journaled, p)
		}
	}
	exec := func(db *DB, group []*sustainedRangeDate, receipts bool) error {
		if len(group) == 0 {
			return nil
		}
		k := len(group)
		ids, thresholds := make([]int32, k), make([]float64, k)
		dts, flags := make([]string, k), make([]string, k)
		gated := make([]bool, k)
		loads := make([]*string, k)
		temps, resps := make([]*float64, k), make([]*float64, k)
		drops, rhrs, dayHRs := make([]*float64, k), make([]*float64, k), make([]*float64, k)
		baselines, sds := make([]float64, k), make([]float64, k)
		var zn, zp, hn, hp []int32
		var zv, hrs []float64
		var starts []time.Time
		var covered []bool
		for i, p := range group {
			in := p.res.signalInputs
			ids[i], dts[i], gated[i], thresholds[i] = int32(i), p.date, p.res.Gated, in.threshold
			f := p.res.Flags
			if f == nil {
				f = []string{}
			}
			raw, err := json.Marshal(f)
			if err != nil {
				return err
			}
			flags[i] = string(raw)
			if !p.res.Gated && isFiniteFloat(p.res.SustainedHRLoadZ) {
				v := strconv.FormatFloat(p.res.SustainedHRLoadZ, 'f', -1, 64)
				loads[i] = &v
			}
			temps[i], resps[i], drops[i], rhrs[i], dayHRs[i] = in.temp, in.resp, in.drop, in.rhr, in.dayHR
			baselines[i], sds[i] = in.baseline, in.baselineSD
			for j, z := range in.hourZ {
				zn, zp, zv = append(zn, int32(i)), append(zp, int32(j+1)), append(zv, z)
			}
			for j, h := range in.series {
				hn, hp = append(hn, int32(i)), append(hp, int32(j+1))
				starts, hrs, covered = append(starts, h.Hour.UTC()), append(hrs, h.Median5minMinHR), append(covered, h.CoverageOK)
			}
		}
		var written int64
		err := db.pool.QueryRow(ctx, sustainedWriteSQL(receipts), ids, dts, gated, loads, flags, thresholds, temps, resps,
			zn, zp, zv, hn, hp, starts, hrs, covered,
			ids, drops, rhrs, dayHRs, baselines, sds).Scan(&written)
		if err != nil {
			return fmt.Errorf("batch save sustained HR load: %w", err)
		}
		return nil
	}
	if len(journaled) > 0 {
		if _, err := withStrictDecisionJournal(ctx, db, func(db *DB, journal bool) (struct{}, error) {
			return struct{}{}, exec(db, journaled, journal)
		}); err != nil {
			return err
		}
	}
	return exec(db, plain, false)
}
