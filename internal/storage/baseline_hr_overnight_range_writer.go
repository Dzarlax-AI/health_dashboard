package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strconv"
	"sync/atomic"
	"time"
)

// errBaselineCommitUnknown marks a chunk whose commit outcome is unknown. The
// range stops there instead of replaying it per date, so a replay cannot race
// a transaction that may still commit.
var errBaselineCommitUnknown = errors.New("overnight HR baseline chunk commit outcome unknown")

// baselineRangeFallbacks counts chunks that fell back to the per-date writer.
// Tests use it to prove a run completed on the batched path.
var baselineRangeFallbacks atomic.Int64

// baselineRangeChunkDates bounds one batched unit. A chunk is resolved and
// written with a fixed number of statements and published atomically. A var
// only so tests can lower it.
var baselineRangeChunkDates = 1024

// baselineMaintenanceChunkDates is the span one maintenance unit (one cacheMu
// hold, one transaction) covers in the baseline phase. It is smaller than the
// writer chunk so foreground ingest still gets the gate every few seconds.
var baselineMaintenanceChunkDates = 128

// baselineMedianRangeSQL evaluates the same median as
// ComputeOvernightHRBaselineContext for many [lo, hi) windows. The LATERAL
// subquery with OFFSET 0 keeps one index range probe per window on
// (metric_name, date) instead of one heart_rate scan, as hrAwakeBaselineSQL
// does. The aggregate has no GROUP BY, so every window yields exactly one row
// (NULL when it holds no quality='ok' sample). Bounds are text and compared
// with the stored text dates exactly as the per-date query does.
//
// The SUBSTRING day range is implied by the text range (a string at or above lo
// has a day prefix at or above lo's, one below hi a prefix at or below hi's), so
// it never changes the result. It keeps the plan bounded without planner
// statistics: right after a bulk import metric_points has none, and the planner
// then picked the partial index idx_points_quality_metric on metric_name alone
// and read every heart_rate point for each window (a 128-date unit held cacheMu
// for 109 s on a 3 500-day corpus). With the day range that index is a narrow
// range scan too. Keep it in step with ComputeOvernightHRBaselineContext.
const baselineMedianRangeSQL = `
	SELECT w.n, m.median
	  FROM unnest($1::text[], $2::text[]) WITH ORDINALITY AS w(lo, hi, n)
	 CROSS JOIN LATERAL (
	       SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY s.qty) AS median
	         FROM (SELECT p.qty FROM metric_points p
	                WHERE p.metric_name = 'heart_rate'
	                  AND p.quality = 'ok'
	                  AND p.date >= w.lo
	                  AND p.date <  w.hi
	                  AND SUBSTRING(p.date, 1, 10) BETWEEN SUBSTRING(w.lo, 1, 10) AND SUBSTRING(w.hi, 1, 10)
	               OFFSET 0) s) m
	 ORDER BY w.n`

// baselineWriteRangeSQL stores the medians as decimal text cast through numeric.
// The per-date writer sends a float64 parameter that the driver inlines as a
// numeric literal, so the real column receives numeric->real of the shortest
// decimal form. A float8->real cast of the same double rounds differently when
// the median of two real samples falls exactly between two reals (a tie), which
// is common because qty is real. The text/numeric route reproduces the literal.
const baselineWriteRangeSQL = `
	UPDATE daily_scores d
	   SET baseline_hr_overnight = u.v::numeric::real
	  FROM unnest($1::text[], $2::text[]) AS u(dt, v)
	 WHERE d.date = u.dt`

// upsertBaselineHROvernightRangeContext writes the overnight baseline for every
// date in [from, to] (inclusive, YYYY-MM-DD). The result for each date equals
// upsertBaselineHROvernightForDateContext: wake resolution reuses the batched
// resolver whose per-date equality is already pinned, window bounds come from
// the same resolveBaselineWindow and formatter, the median uses the same SQL
// aggregate over the same predicates, and a date without a valid median is
// left untouched (never overwritten with NULL).
//
// Dates are processed in chunks of baselineRangeChunkDates, each in its own
// transaction (a savepoint when the caller already holds one). A chunk that is
// confirmed rolled back is replayed, with everything after it, through the
// per-date writer. An unknown commit outcome is fatal. The baseline writes no
// decision receipts, so there is no journal to keep in step.
func (s *DB) upsertBaselineHROvernightRangeContext(ctx context.Context, from, to string, loc *time.Location) error {
	if loc == nil {
		loc = time.UTC
	}
	if _, err := time.ParseInLocation(isoDate, from, loc); err != nil {
		return err
	}
	if _, err := time.ParseInLocation(isoDate, to, loc); err != nil {
		return err
	}
	chunkFrom := from
	for chunkFrom <= to {
		dates := make([]string, 0, baselineRangeChunkDates)
		for d := chunkFrom; d <= to && len(dates) < baselineRangeChunkDates; {
			dates = append(dates, d)
			next, err := addDay(d)
			if err != nil {
				return err
			}
			d = next
		}
		err := s.writeBaselineHROvernightChunk(ctx, dates, loc)
		if err != nil && maintenanceFatalMarker(err) {
			return fmt.Errorf("overnight HR baseline: chunk from %s: %w", chunkFrom, err)
		}
		if err != nil && s.maintenanceUnit && maintenanceMustPropagate(ctx, err) {
			// Inside a maintenance unit the runner owns the transaction and the
			// gate: a confirmed rollback goes up so it can release the gate and
			// retry smaller with a fresh budget, not replay per date in this unit.
			return fmt.Errorf("overnight HR baseline: chunk from %s: %w", chunkFrom, err)
		}
		if err != nil {
			baselineRangeFallbacks.Add(1)
			log.Printf("overnight HR baseline range writer fell back to per-date path from %s: %v", chunkFrom, err)
			for d := chunkFrom; d <= to; {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := s.upsertBaselineHROvernightForDateContext(ctx, d, loc); err != nil {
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

func (s *DB) writeBaselineHROvernightChunk(ctx context.Context, dates []string, loc *time.Location) error {
	// Phase A (no database access): parse exactly as the per-date path does.
	days := make([]time.Time, len(dates))
	for i, date := range dates {
		d, err := time.ParseInLocation(isoDate, date, loc)
		if err != nil {
			return err
		}
		days[i] = d
	}

	_, nested := s.pool.(*cacheTransaction)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		if nested {
			// A failed SAVEPOINT may leave the caller's transaction aborted: no replay.
			return fmt.Errorf("%w: begin savepoint: %w", errBaselineCommitUnknown, err)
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
	err = func() error {
		var pool storagePool
		if ct, ok := tx.(*cacheTransaction); ok {
			pool = ct
		} else {
			pool = &cacheTransaction{Tx: tx, ctx: ctx}
		}
		db := &DB{pool: pool, profileGraphSchema: s.profileGraphSchema}

		// Phase B: wake resolution for the chunk (three statements).
		wakes, err := db.WakeTimesForDatesContext(ctx, days, loc)
		if err != nil {
			return err
		}
		if len(wakes) != len(days) {
			return fmt.Errorf("resolved %d of %d wake times", len(wakes), len(days))
		}
		const dateLayout = "2006-01-02 15:04:05 -0700"
		los := make([]string, len(days))
		his := make([]string, len(days))
		for i, d := range days {
			// A successful resolver answer is wakeOK=true, as in the per-date path.
			start, end, _ := resolveBaselineWindow(d, wakes[i].WakeHour, !wakes[i].WakeKnown, true, loc)
			los[i], his[i] = start.In(loc).Format(dateLayout), end.In(loc).Format(dateLayout)
		}

		// Phase C: all medians in one statement.
		rows, err := db.pool.Query(ctx, baselineMedianRangeSQL, los, his)
		if err != nil {
			return err
		}
		var outDates []string
		var outValues []string
		seen := 0
		for rows.Next() {
			var n int64
			var med sql.NullFloat64
			if err := rows.Scan(&n, &med); err != nil {
				rows.Close()
				return err
			}
			if int(n) != seen+1 || int(n) > len(dates) {
				rows.Close()
				return fmt.Errorf("unexpected median row %d after %d", n, seen)
			}
			seen++
			if !med.Valid || !isFiniteFloat(med.Float64) {
				continue
			}
			outDates, outValues = append(outDates, dates[n-1]), append(outValues, strconv.FormatFloat(med.Float64, 'f', -1, 64))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if seen != len(dates) {
			return fmt.Errorf("returned %d of %d medians", seen, len(dates))
		}

		// Phase D: one write for every date that has a value.
		if len(outDates) == 0 {
			return nil
		}
		_, err = db.pool.Exec(ctx, baselineWriteRangeSQL, outDates, outValues)
		return err
	}()
	settled = true // every path below commits or rolls back explicitly
	if err != nil {
		// The chunk is only known to be gone once the rollback itself succeeds.
		if rbErr := rollbackWithCleanupTimeout(ctx, tx); rbErr != nil {
			return fmt.Errorf("%w: rollback failed: %w (after: %w)", errBaselineCommitUnknown, rbErr, err)
		}
		return err
	}
	if err := s.commitBriefingWrite(ctx, tx); err != nil {
		if nested {
			// RELEASE SAVEPOINT failed: the parent may be aborted, never replay.
			return fmt.Errorf("%w: release savepoint: %w", errBaselineCommitUnknown, err)
		}
		if commitKnownRolledBack(err) {
			return err // the transaction is known not to have committed
		}
		return fmt.Errorf("%w: %w", errBaselineCommitUnknown, err)
	}
	return nil
}

// baselineChunkEnd returns the last date of the maintenance unit that starts at
// date, clamped to through (when non-empty).
func baselineChunkEnd(date, through string) (string, error) {
	t, err := time.Parse(isoDate, date)
	if err != nil {
		return "", err
	}
	end := t.AddDate(0, 0, baselineMaintenanceChunkDates-1).Format(isoDate)
	if through != "" && end > through {
		end = through
	}
	if end < date {
		end = date
	}
	return end, nil
}
