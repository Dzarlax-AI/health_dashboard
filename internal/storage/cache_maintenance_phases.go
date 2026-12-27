package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// maintenancePhaseChunkDates is the number of dates one recovery, passive,
// acute, chronic or derived maintenance unit covers: one cacheMu hold, one
// transaction, one call of the phase's range function. The units stay small
// enough that foreground ingest regains the gate every few seconds, and large
// enough that the per-call preloads (a 180-day window of source rows, prior
// labels, source epochs) and the range writers' batching amortise. A unit that
// is rolled back or times out is retried as 8, then 1 dates.
var maintenancePhaseChunkDates = 32

// maintenanceChunkTimeout is the budget of a unit that covers more than one date.
var maintenanceChunkTimeout = 3 * time.Minute

// maintenanceDerivedRange selects the batched readiness write. Tests switch it
// off to run rebuildMaintenanceDependencies per date as the oracle for parity.
var maintenanceDerivedRange = true

// maintenanceSustainedChunkDates is the span of one sustained HR load unit. A
// 128-date chunk was measured at about 2.8 s with an 8.6 MB largest statement,
// well inside maintenanceChunkTimeout.
var maintenanceSustainedChunkDates = 128

// maintenanceGridChunkDates is the span of one grid unit: the year-long
// verified query ran in 2-3 s, so 128 dates stay far inside the unit timeout.
var maintenanceGridChunkDates = 128

// maintenancePhaseSpan returns the chunk size and the unit timeout for a phase.
// A span of one date keeps the original 30 s budget; ranges get the baseline
// phase's 3 minutes.
func maintenancePhaseSpan(phase string) (dates int, timeout time.Duration) {
	switch phase {
	case "aggregates":
		dates = 1
		if maintenanceAggregatesRange {
			dates = maintenanceAggregateChunkDates
		}
	case "baseline":
		dates = baselineMaintenanceChunkDates
	case "sustained":
		dates = maintenanceSustainedChunkDates
	case "grid":
		dates = maintenanceGridChunkDates
	case "recovery", "passive", "acute", "chronic", "derived":
		dates = maintenancePhaseChunkDates
	default:
		dates = 1
	}
	if dates < 1 {
		dates = 1
	}
	timeout = 30 * time.Second
	if dates > 1 {
		timeout = maintenanceChunkTimeout
	}
	return dates, timeout
}

// maintenanceUnitEnd returns the last date the unit starting at date covers:
// date plus the phase's chunk, clamped to through.
func maintenanceUnitEnd(phase, date, through string) (last string, timeout time.Duration, err error) {
	return maintenanceUnitEndCapped(phase, date, through, 0)
}

// maintenanceUnitEndCapped is maintenanceUnitEnd with the span limited to
// capDates dates (0: no cap). A capped unit is a retry after a confirmed rollback.
func maintenanceUnitEndCapped(phase, date, through string, capDates int) (last string, timeout time.Duration, err error) {
	dates, _ := maintenancePhaseSpan(phase)
	if capDates > 0 && dates > capDates {
		dates = capDates
	}
	t, err := time.Parse(isoDate, date)
	if err != nil {
		return "", 0, err
	}
	last = t.AddDate(0, 0, dates-1).Format(isoDate)
	if through != "" && last > through {
		last = through
	}
	if last < date {
		last = date
	}
	// The budget follows the span the unit really covers, after the retry cap
	// and the clamp to through: a 1-date unit gets the single-date budget.
	timeout = 30 * time.Second
	if daysBetween(date, last) > 1 {
		timeout = maintenanceChunkTimeout
	}
	return last, timeout, nil
}

// floorLookup hides every day before floor from lookup (empty floor: no clip).
func floorLookup(lookup DailyValueLookup, floor string) DailyValueLookup {
	if floor == "" {
		return lookup
	}
	return func(date string) (*float64, bool) {
		if date < floor {
			return nil, false
		}
		return lookup(date)
	}
}

// maintenanceFatalMarker reports whether err carries a range-writer sentinel
// that says the outcome of a nested chunk is unknown or that its parent
// transaction was left unusable (failed SAVEPOINT / RELEASE, failed rollback,
// protocol mismatch). Such an error may also wrap a 40001/40P01 (the original
// failure, or the release failing with a deadlock); the SQLSTATE must not turn
// it into a retry.
func maintenanceFatalMarker(err error) bool {
	for _, marker := range []error{
		errChronicCommitUnknown, errBaselineCommitUnknown,
		errSustainedCommitUnknown, errSustainedReleaseFailed, errSustainedNeedsSimpleProtocol,
		errPublicationSavepointFailed, errDecisionJournalSavepointFailed,
		errAggregateSavepointFailed,
	} {
		if errors.Is(err, marker) {
			return true
		}
	}
	return false
}

// maintenanceRollbackConfirmed reports whether a failed unit is known to have
// left nothing behind and may be retried as smaller units: the server rolled it
// back (pgx.ErrTxCommitRollback, serialization failure 40001, deadlock 40P01).
// Every other failure, including an unknown commit outcome (08006, 08007, 40003,
// transport errors), stays fatal and is never retried.
func maintenanceRollbackConfirmed(err error) bool {
	if maintenanceFatalMarker(err) {
		return false
	}
	if errors.Is(err, pgx.ErrTxCommitRollback) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "40P01")
}

// maintenanceMustPropagate reports whether err has to reach the maintenance
// runner untouched: a fatal marker (unknown outcome or a nested savepoint that
// left the unit unusable), a confirmed server rollback (40001, 40P01,
// pgx.ErrTxCommitRollback), or a spent context (the caller's, or one carried in
// the error chain).
//
// It has precedence over EVERY fallback, miss-translation or replay decision
// reachable from a maintenance unit: per-date replays in the range writers, the
// uncaptured-calculation fallback of the decision journal, "not published"
// mappings (pgx.ErrNoRows, 42P01), malformed-publication handling, and
// liveness probes. Those paths are only valid for errors that leave the unit's
// transaction usable and its outcome known; an error combined with a marker (for
// example ErrNoRows wrapped together with a failed ROLLBACK TO SAVEPOINT) must
// never be absorbed because one of its wrapped errors looks harmless. Check it
// first, then apply the fallback to what remains.
//
// Callers outside a unit may skip the confirmed-rollback part (a pooled
// statement that deadlocked can safely fall back); the marker and context
// parts apply everywhere.
func maintenanceMustPropagate(ctx context.Context, err error) bool {
	return propagateUnitError(ctx, err, true)
}

// propagateUnitError is maintenanceMustPropagate with the confirmed-rollback
// part switched by inUnit. A statement on a pooled connection that rolled back
// (40001/40P01) left nothing behind and its caller may fall back safely; only a
// transaction-bound read inside a maintenance unit hands it to the runner. The
// marker and context parts apply to every caller.
func propagateUnitError(ctx context.Context, err error, inUnit bool) bool {
	if err == nil {
		return false
	}
	if maintenanceFatalMarker(err) {
		return true
	}
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	return inUnit && maintenanceRollbackConfirmed(err)
}

// daysBetween is the number of dates in the inclusive span [from, to].
func daysBetween(from, to string) int {
	a, errA := time.Parse(isoDate, from)
	b, errB := time.Parse(isoDate, to)
	if errA != nil || errB != nil {
		return 1
	}
	return int(b.Sub(a).Hours()/24+0.5) + 1
}

// maintenanceRetryable reports whether a failed unit may be retried as smaller
// units: a confirmed server rollback, or the unit's own deadline expiring while
// the caller's context is still live (the unit's transaction is rolled back with
// a background context, so nothing of it remains). Unknown commit outcomes are
// never retried.
func maintenanceRetryable(parent, unit context.Context, err error) bool {
	var commit *cacheCommitError
	if errors.As(err, &commit) {
		// The outer COMMIT was attempted: only a confirmed rollback is retryable,
		// a deadline or transport error there leaves the outcome unknown.
		if parent.Err() == nil && errors.Is(unit.Err(), context.DeadlineExceeded) && pgconn.SafeToRetry(commit.err) {
			// The deadline expired after the callback but before COMMIT was
			// sent: nothing reached the server, the unit rolled back.
			return true
		}
		return maintenanceRollbackConfirmed(commit.err)
	}
	// Precedence for an error raised before the outer COMMIT:
	//  1. the unit's own deadline expired with a live caller: the connection was
	//     closed, so nested rollbacks report "conn closed" wrapped in a fatal
	//     marker, yet the outer transaction never committed and rolled back. This
	//     is retryable whatever the marker says;
	//  2. otherwise a fatal marker wins over any SQLSTATE it wraps (a failed
	//     RELEASE SAVEPOINT with 40P01, a failed rollback after a deadlock): the
	//     outcome is not confirmed, so stop;
	//  3. otherwise only a confirmed rollback is retryable.
	if parent.Err() == nil && errors.Is(unit.Err(), context.DeadlineExceeded) {
		return true
	}
	if maintenanceFatalMarker(err) {
		return false
	}
	return maintenanceRollbackConfirmed(err)
}

// maintenanceLadder remembers the reduced spans a runner stepped down to. A
// frame holds until the end of the interval whose unit failed, so a runner does
// not return to the full span (and pay another full timeout while holding the
// gate) inside an interval that is known to fail at that size; right after the
// interval the phase's normal span is tried again. Frames nest: an 8-date unit
// that fails inside a failed 32-date interval adds a 1-date frame for its own
// interval, and the 8-date frame stays until the 32-date interval ends.
type maintenanceLadder struct {
	frames []maintenanceLadderFrame
}

type maintenanceLadderFrame struct {
	phase string
	span  int
	until string
}

// stepDown records that the unit [from, last] of phase failed and is retried in
// units of span dates.
func (l *maintenanceLadder) stepDown(phase string, span int, last string) {
	l.frames = append(l.frames, maintenanceLadderFrame{phase: phase, span: span, until: last})
}

// capFor returns the span limit for a unit of phase starting at date (0: none)
// and forgets frames that no longer apply.
func (l *maintenanceLadder) capFor(phase, date string) int {
	kept := l.frames[:0]
	limit := 0
	for _, f := range l.frames {
		if f.phase != phase || f.until < date {
			continue
		}
		kept = append(kept, f)
		if limit == 0 || f.span < limit {
			limit = f.span
		}
	}
	l.frames = kept
	return limit
}

// maintenanceSmallerSpan is the retry ladder after a rollback or timeout of a
// unit that covered dates dates: 32 -> 8 -> 1 (0: nothing smaller, fail).
func maintenanceSmallerSpan(dates int) int {
	switch {
	case dates > 8:
		return 8
	case dates > 1:
		return 1
	}
	return 0
}

// runMaintenanceUnit writes one phase for the inclusive span [from, to] inside
// the caller's transaction. observationFrom and observationThrough are the whole
// run's horizon, which Recovery needs to judge candidate maturity.
// maintenanceUnitObserver, when set by a test, sees every attempted unit.
var maintenanceUnitObserver func(phase, from, to string)

func (s *DB) runMaintenanceUnit(ctx context.Context, phase, from, to, tz string, loc *time.Location, observationFrom, observationThrough string) error {
	// The unit's DB lives for one transaction; clipping makes a range call see
	// exactly the history the per-date calls it replaces were given.
	s.maintenanceUnit = true
	defer func() { s.maintenanceUnit = false }()
	if maintenanceUnitObserver != nil {
		maintenanceUnitObserver(phase, from, to)
	}
	switch phase {
	case "baseline":
		// One night further: the awake hours of the last date end with the next night.
		if err := s.refreshDeviceNights(ctx, from, addDaysText(to, 1)); err != nil {
			return err
		}
		if maintenancePerDateWriters {
			return s.perDateMaintenanceWrite(from, to, func(d string) error {
				return s.upsertBaselineHROvernightForDateContext(ctx, d, loc)
			})
		}
		return s.upsertBaselineHROvernightRangeContext(ctx, from, to, loc)
	case "sustained":
		if maintenancePerDateWriters {
			return s.perDateMaintenanceWrite(from, to, func(d string) error {
				_, err := s.upsertSustainedHRLoadForDateContext(ctx, d, loc)
				return err
			})
		}
		return s.dispatchSustained(ctx, from, to, loc)
	case "recovery":
		epochs, err := s.loadSourceEpochRunCache()
		if err != nil {
			return err
		}
		_, err = s.backfillRecoveryStabilitySnapshotsForMaintenance(from, to, observationFrom, observationThrough, epochs, true)
		return err
	case "passive":
		if err := validateReadinessDateRange(from, to, "BackfillPassiveEfficiencySnapshots"); err != nil {
			return err
		}
		epochs, err := s.loadSourceEpochRunCache()
		if err != nil {
			return err
		}
		_, err = s.backfillPassiveEfficiencySnapshotsClipped(from, to, epochs, true)
		return err
	case "acute":
		_, err := s.BackfillAcuteRiskSnapshots(from, to)
		return err
	case "chronic":
		_, err := s.BackfillChronicLoadSnapshots(from, to)
		return err
	case "derived":
		return s.rebuildMaintenanceDependenciesRange(ctx, from, to, tz)
	case "grid":
		return s.rebuildGridRange(ctx, from, to)
	default:
		return fmt.Errorf("unsupported maintenance phase %q", phase)
	}
}

// maintenancePerDateWriters makes the baseline and sustained phases call the
// original per-date writers instead of the range writers. Only the parity tests
// set it, so their reference arm shares no range-writer code with the chunked arm.
var maintenancePerDateWriters = false

func (s *DB) perDateMaintenanceWrite(from, to string, write func(date string) error) error {
	for d := from; d <= to; {
		if err := write(d); err != nil {
			return err
		}
		t, err := time.Parse(isoDate, d)
		if err != nil {
			return err
		}
		d = t.AddDate(0, 0, 1).Format(isoDate)
	}
	return nil
}

// dispatchSustained is the single place that decides how the sustained phase
// writes a span: one call of the range writer, which opens a savepoint inside
// the unit's transaction. Inside a unit a confirmed rollback returns here and
// reaches the runner's ladder.
func (s *DB) dispatchSustained(ctx context.Context, from, to string, loc *time.Location) error {
	return s.upsertSustainedHRLoadRangeContext(ctx, from, to, loc)
}

// rebuildMaintenanceDependenciesRange is rebuildMaintenanceDependencies for the
// inclusive span [from, to]: readiness for every date in two reads and one
// UPDATE, then the historical Energy repair per date in the same transaction.
//
// Readiness parity. computeReadinessHistoryAt(ctx, 1, d) scores d from the
// calendar window d-29..d of three metric series and writes the score only when
// d itself has data (otherwise its single output is an earlier date, which the
// caller discards). The range path reads the same series for [from-31, to],
// builds the same input for each date that has data, and scores them in one
// "history" call. Scoring is a pure function of the input; it reads nothing from
// daily_scores, so no date depends on a score written earlier in the span.
// readiness and score_version are INTEGER columns, so the batched UPDATE needs
// no cast tricks.
//
// Receipts. Each scored date journals (history/<date>, input hash) exactly as the
// per-date call did. A date without data also journaled its predecessor when one
// lay within 31 days, scored over a window clipped at d-31; to keep receipts
// identical those dates build the same clipped input from the span's day series and
// a night read of exactly d-31..d (readinessHistoryInputsWithin), scored one by one.
func (s *DB) rebuildMaintenanceDependenciesRange(ctx context.Context, from, to, tz string) error {
	fromT, err := time.Parse(isoDate, from)
	if err != nil {
		return err
	}
	if _, err := time.Parse(isoDate, to); err != nil {
		return err
	}
	if !maintenanceDerivedRange {
		for d := from; d <= to; {
			if err := s.rebuildMaintenanceDependencies(ctx, d, tz); err != nil {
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
	if to < from {
		return fmt.Errorf("derived maintenance span %s..%s is reversed", from, to)
	}
	window := readinessHistoryWindowDays
	readFrom := fromT.AddDate(0, 0, -(window + 1)).Format(isoDate)
	hrvMap, rhrMap, sleepMap, err := s.readinessSourceMaps(ctx, readFrom, to)
	if err != nil {
		return err
	}
	// Night heart rate and HRV (formula 5): every night of the span and the 31 days before it, in one pass.
	var nights map[string]*readinessNightRow
	has := make(map[string]bool, len(sleepMap))
	if readinessNightWindowDisabled {
		for _, m := range []map[string]float64{hrvMap, rhrMap, sleepMap} {
			for d := range m {
				has[d] = true
			}
		}
	} else {
		if nights, err = s.readinessNights(ctx, readFrom, to); err != nil {
			return err
		}
		for _, d := range readinessNightDataDates(sleepMap, nights, "", to) {
			has[d] = true
		}
	}
	var inputs []readinessScoreInput
	var gaps, unscored []string
	for d := from; d <= to; {
		if has[d] {
			if readinessNightWindowDisabled {
				inputs = append(inputs, legacyReadinessHistoryInputs([]string{d}, hrvMap, rhrMap, sleepMap)...)
			} else {
				inputs = append(inputs, readinessHistoryInputs([]string{d}, sleepMap, nights)...)
			}
		} else {
			// Only a predecessor inside the per-date read window (d-31..d-1)
			// could have made the per-date call do anything.
			for back := 1; back <= window+1; back++ {
				if has[subtractDays(d, back)] {
					gaps = append(gaps, d)
					break
				}
			}
		}
		next, err := addDay(d)
		if err != nil {
			return err
		}
		d = next
	}

	if len(inputs) > 0 {
		scores, err := s.scoreHistoryInputs(ctx, inputs)
		if err != nil {
			return err
		}
		if len(scores) != len(inputs) {
			return fmt.Errorf("readiness history returned %d scores for %d dates", len(scores), len(inputs))
		}
		dates := make([]string, len(inputs))
		values := make([]*int32, len(inputs))
		for i, p := range scores {
			dates[i] = inputs[i].Date
			if p.HasScore() {
				v := int32(p.RawScore)
				values[i] = &v
			}
		}
		if _, err := s.execBriefingWrite(ctx, `
			UPDATE daily_scores d SET readiness = u.v, score_version = $3
			  FROM unnest($1::text[], $2::int[]) AS u(dt, v)
			 WHERE d.date = u.dt`, dates, values, ScoreVersion); err != nil {
			return err
		}
	}
	// A date the current formula did not score (no input of its own, or under
	// formula 5 no night window) keeps no score: see clearWithdrawnReadiness.
	scored := make(map[string]bool, len(inputs))
	for i := range inputs {
		scored[inputs[i].Date] = true
	}
	for d := from; d <= to; {
		if !scored[d] {
			unscored = append(unscored, d)
		}
		next, err := addDay(d)
		if err != nil {
			return err
		}
		d = next
	}
	if err := s.clearWithdrawnReadiness(ctx, unscored); err != nil {
		return err
	}
	// Gap receipts reuse the day series already read for the span (science audit stage 5), clipped to the
	// window d-31..d the per-date call read. The night series is still read per gap over exactly that window:
	// readiness_night_vitals_v1 bounds its stage rows by the earliest and latest episode of the read, so a
	// wider read can admit an awake interval a narrow one does not and change a night's points_version (and
	// with it the receipt). Each gap is scored on its own: two gaps after the same date journal that date with
	// different clipped windows under the same case id.
	sort.Strings(gaps)
	for _, d := range gaps {
		lo := subtractDays(d, window+1)
		var gapNights map[string]*readinessNightRow
		if !readinessNightWindowDisabled {
			var err error
			if gapNights, err = s.readinessNights(ctx, lo, d); err != nil {
				return err
			}
		}
		inputs := readinessHistoryInputsWithin(1, lo, d, hrvMap, rhrMap, sleepMap, gapNights)
		if _, _, err := s.readReadinessScoresSource(ctx, "history", inputs); err != nil {
			return err
		}
	}

	for d := from; d <= to; {
		if d < s.Today() { // Only completed historical days receive synthetic EOD rows.
			if err := s.repairHistoricalEnergyDate(ctx, d, tz); err != nil {
				return err
			}
		}
		next, err := addDay(d)
		if err != nil {
			return err
		}
		d = next
	}
	return nil
}

// scoreHistoryInputs scores history inputs with the per-date semantics of the
// old maintenance: a date whose decision is published by dbt takes the published
// result, every other date is evaluated. Publication is looked up per date, so a
// chunk that is only partly published gives each date the answer it would have
// had alone, whatever its neighbours or the retry size.
func (s *DB) scoreHistoryInputs(ctx context.Context, inputs []readinessScoreInput) ([]health.ReadinessProjection, error) {
	published := map[string]health.ReadinessProjection{}
	if s.profileGraphSchema == "" {
		payload, err := json.Marshal(inputs)
		if err != nil {
			return nil, err
		}
		if published, err = s.publishedReadinessScoresByDate(ctx, "history", payload, readinessFormula(inputs)); err != nil {
			return nil, err
		}
	}
	misses := make([]readinessScoreInput, 0, len(inputs))
	for _, in := range inputs {
		if _, ok := published[in.Date]; !ok {
			misses = append(misses, in)
		}
	}
	var evaluated []health.ReadinessProjection
	if len(misses) > 0 {
		// Strict: if capturing the batch's receipts fails, one bad receipt must
		// not silently drop the receipts of every date in the chunk. Fall back to
		// one call per date, which keeps best-effort capture per date exactly as
		// the per-date maintenance had it.
		var err error
		evaluated, err = s.evaluateReadinessMisses(ctx, "history", misses, true)
		if err != nil {
			// First, before the liveness probe and the per-date replay: a fatal
			// marker (failed journal savepoint), a confirmed rollback or a spent
			// context goes to the runner as it is.
			if maintenanceMustPropagate(ctx, err) {
				return nil, err
			}
			// Without a journal savepoint the scoring ran directly in the outer
			// transaction. If the failure aborted it (25P02 on any statement), a
			// per-date retry cannot work and would hide the original error from
			// the runner: propagate it.
			if _, probe := s.pool.Exec(ctx, `SELECT 1`); probe != nil {
				return nil, err
			}
			evaluated = evaluated[:0]
			for _, in := range misses {
				one, err := s.evaluateReadinessMisses(ctx, "history", []readinessScoreInput{in}, false)
				if err != nil {
					return nil, err
				}
				evaluated = append(evaluated, one...)
			}
		}
		if len(evaluated) != len(misses) {
			return nil, fmt.Errorf("readiness history returned %d scores for %d dates", len(evaluated), len(misses))
		}
	}
	out := make([]health.ReadinessProjection, 0, len(inputs))
	next := 0
	for _, in := range inputs {
		if p, ok := published[in.Date]; ok {
			out = append(out, p)
			continue
		}
		out = append(out, evaluated[next])
		next++
	}
	return out, nil
}

// clearWithdrawnReadiness clears the readiness score of dates that no longer
// have any readiness input (HRV, resting HR or sleep point) of their own. No
// writer scores such a date, so a stored score can only come from inputs that
// were deleted since; a clean rebuild has none. Rows without a score are left
// untouched.
func (s *DB) clearWithdrawnReadiness(ctx context.Context, dates []string) error {
	if len(dates) == 0 {
		return nil
	}
	if clearWithdrawnReadinessHook != nil {
		clearWithdrawnReadinessHook()
	}
	// The statement re-checks the inputs itself, with the predicate
	// readinessSourceMaps reads them by: an input committed after the caller's
	// read (an ingest, and a score saved for it by the readiness request path)
	// keeps the score. Every input commit also marks its date dirty, so a
	// write racing this very statement is rescored by the next pass.
	// A score of an older formula never survives (formula 5 does not score a
	// date with day HRV or resting HR but no night). A current-formula score is
	// kept while an input exists: it was saved after this pass read its inputs.
	// The inputs re-checked are the current formula's: formula 5 scores from a
	// sleep point or a completed night, formula 4 from day HRV, resting HR or sleep.
	_, err := s.execBriefingWrite(ctx, clearWithdrawnReadinessSQL(readinessNightWindowDisabled), dates, ScoreVersion)
	return err
}

func clearWithdrawnReadinessSQL(formula4 bool) string {
	inputs := `NOT EXISTS (
		       SELECT 1 FROM metric_points p
		        WHERE SUBSTRING(p.date,1,10) = d.date
		          AND p.metric_name = 'sleep_total'
		          AND p.qty > 0 AND p.quality = 'ok')
		   AND NOT EXISTS (SELECT 1 FROM completed_night_sleep n WHERE n.wake_date = d.date)`
	if formula4 {
		inputs = `NOT EXISTS (
		       SELECT 1 FROM metric_points p
		        WHERE SUBSTRING(p.date,1,10) = d.date
		          AND p.metric_name IN ('heart_rate_variability', 'resting_heart_rate', 'sleep_total')
		          AND p.qty > 0 AND p.quality = 'ok')`
	}
	return `UPDATE daily_scores d SET readiness = NULL, score_version = NULL
		 WHERE d.date = ANY($1::text[]) AND d.readiness IS NOT NULL
		   AND (d.score_version IS DISTINCT FROM $2 OR (` + inputs + `))`
}

// clearWithdrawnReadinessHook, when set by a test, runs after the inputs were
// read and before the clearing statement.
var clearWithdrawnReadinessHook func()
