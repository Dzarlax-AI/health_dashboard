package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
)

// SleepDurationBalanceAlgorithmVersion identifies the transparent accounting
// implementation. v2 (sleep #32, D-3, plan 5a p.3): default 7 h goal with a
// goal_source, balance over measured periods only (from 6 of 14), state
// "partial" for 6-13. v3: a night that is over counts before the phone closes its
// period (withFinishedNights). It is deliberately separate from any future model of sleep
// need, readiness, or recommendation.
const SleepDurationBalanceAlgorithmVersion = "sleep-duration-balance-v3"

// SleepPeriodCoverageCommitment attests that the controlled adapter read one
// complete tenant-local noon-to-noon window. A complete window may contain no
// sleep episodes; absent coverage remains unknown rather than zero sleep.
type SleepPeriodCoverageCommitment struct {
	WakeDate             string
	SourceEpoch          string
	CaptureCompleteness  string
	CoverageGeneration   string
	CoveredIntervalStart time.Time
	CoveredIntervalEnd   time.Time
	ObservedAt           time.Time
	InputHash            string
}

// CompletedSleepEpisodeCommitment is a selected, non-overlapping asleep
// interval belonging to one fully covered balance period. It intentionally
// differs from completed_night_sleep: naps are first-class inputs here.
type CompletedSleepEpisodeCommitment struct {
	EpisodeID          string
	WakeDate           string
	Start              time.Time
	End                time.Time
	Source             string
	SourceEpoch        string
	InputHash          string
	CoverageGeneration string
	CaptureState       string
	DurationAssessment string
	ObservedAt         time.Time
}

func (s *DB) EnsureSleepDurationBalanceTablesContext(ctx context.Context) error {
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS sleep_period_coverage (
			wake_date               TEXT PRIMARY KEY,
			source_epoch            TEXT NOT NULL,
			capture_completeness    TEXT NOT NULL,
			coverage_generation     TEXT NOT NULL,
			covered_interval_start  TIMESTAMPTZ NOT NULL,
			covered_interval_end    TIMESTAMPTZ NOT NULL,
			observed_at             TIMESTAMPTZ NOT NULL,
			input_hash              TEXT NOT NULL
		)`,
		`ALTER TABLE sleep_period_coverage ADD COLUMN IF NOT EXISTS ingest_record_id BIGINT REFERENCES health_records(id)`,
		`CREATE TABLE IF NOT EXISTS completed_sleep_episode (
			episode_id              TEXT PRIMARY KEY,
			wake_date               TEXT NOT NULL,
			start_at                TIMESTAMPTZ NOT NULL,
			end_at                  TIMESTAMPTZ NOT NULL,
			source                  TEXT NOT NULL,
			source_epoch            TEXT NOT NULL,
			input_hash              TEXT NOT NULL,
			coverage_generation     TEXT NOT NULL,
			capture_state           TEXT NOT NULL,
			duration_assessment     TEXT NOT NULL,
			observed_at             TIMESTAMPTZ NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_completed_sleep_episode_wake_start
			ON completed_sleep_episode(wake_date, start_at)`,
		`CREATE TABLE IF NOT EXISTS sleep_goal (
			effective_date          TEXT PRIMARY KEY,
			goal_hours              DOUBLE PRECISION NOT NULL,
			version                 TEXT NOT NULL,
			created_at              TIMESTAMPTZ NOT NULL,
			updated_at              TIMESTAMPTZ NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS sleep_duration_balance_snapshot (
			wake_date               TEXT PRIMARY KEY,
			window_start_date       TEXT NOT NULL,
			calculated_through      TIMESTAMPTZ NOT NULL,
			state                   TEXT NOT NULL,
			confidence              TEXT NOT NULL,
			incomplete_reason       TEXT NOT NULL DEFAULT '',
			last_complete_date      TEXT NOT NULL DEFAULT '',
			balance_hours           DOUBLE PRECISION,
			periods                 JSONB NOT NULL,
			input_hash              TEXT NOT NULL,
			algorithm_version       TEXT NOT NULL,
			calculated_at           TIMESTAMPTZ NOT NULL
		)`,
		`ALTER TABLE sleep_duration_balance_snapshot ADD COLUMN IF NOT EXISTS goal_source TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sleep_duration_balance_snapshot ADD COLUMN IF NOT EXISTS measured_periods INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := s.pool.Exec(ctx, ddl); err != nil {
			return err
		}
	}
	return nil
}

// ApplySleepPeriodSnapshot atomically replaces one covered period's selected
// episodes. A replay with the same exact input hash is a no-op; a correction
// never leaves mixed generations behind.
func (s *DB) ApplySleepPeriodSnapshot(ctx context.Context, coverage SleepPeriodCoverageCommitment, episodes []CompletedSleepEpisodeCommitment) (bool, error) {
	return s.applySleepPeriodSnapshot(ctx, nil, coverage, episodes)
}

// ApplyIngestSleepPeriodSnapshot orders ordinary and deferred uploads by their
// original raw receipt. Direct writes keep their existing explicit semantics.
func (s *DB) ApplyIngestSleepPeriodSnapshot(ctx context.Context, recordID int64, coverage SleepPeriodCoverageCommitment, episodes []CompletedSleepEpisodeCommitment) (bool, error) {
	return s.applySleepPeriodSnapshot(ctx, &recordID, coverage, episodes)
}

func (s *DB) applySleepPeriodSnapshot(ctx context.Context, recordID *int64, coverage SleepPeriodCoverageCommitment, episodes []CompletedSleepEpisodeCommitment) (bool, error) {
	// The period and its episodes are skipped together; reconciliation would
	// otherwise walk every day from the epoch date.
	if skipImplausibleSleepDate("applySleepPeriodSnapshot", coverage.WakeDate) {
		return false, nil
	}
	// A failed timezone read is transient: the caller keeps the receipt
	// pending instead of rejecting a valid period against the wrong zone.
	loc, err := s.reportTZLocationStrict(ctx)
	if err != nil {
		return false, err
	}
	if err := validateSleepPeriodCoverageCommitment(coverage, loc); err != nil {
		return false, fmt.Errorf("%w: %v", ErrInvalidSleepPeriodSnapshot, err)
	}
	if err := validateCompletedSleepEpisodeCommitments(coverage, episodes); err != nil {
		return false, fmt.Errorf("%w: %v", ErrInvalidSleepPeriodSnapshot, err)
	}
	inputHash, err := sleepPeriodSnapshotInputHash(coverage, episodes)
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrInvalidSleepPeriodSnapshot, err)
	}
	coverage.InputHash = inputHash
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	// Journal before the period rows, as ordinary ingestion locks: a replaced night changes the
	// night window of its wake date (readiness formula 5), so the date is marked dirty in this commit.
	cacheState, err := lockCacheMaintenanceRow(ctx, tx)
	if err != nil {
		return false, err
	}

	var existingHash string
	err = tx.QueryRow(ctx, `SELECT input_hash FROM sleep_period_coverage WHERE wake_date=$1 FOR UPDATE`, coverage.WakeDate).Scan(&existingHash)
	if err != nil && err != pgx.ErrNoRows {
		return false, err
	}
	if existingHash == coverage.InputHash && recordID == nil {
		if err := tx.Commit(ctx); err != nil {
			return false, err
		}
		return false, nil
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO sleep_period_coverage(
			wake_date,source_epoch,capture_completeness,coverage_generation,
			covered_interval_start,covered_interval_end,observed_at,input_hash,ingest_record_id
		) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT(wake_date) DO UPDATE SET
			source_epoch=excluded.source_epoch,
			capture_completeness=excluded.capture_completeness,
			coverage_generation=excluded.coverage_generation,
			covered_interval_start=excluded.covered_interval_start,
			covered_interval_end=excluded.covered_interval_end,
			observed_at=CASE WHEN sleep_period_coverage.input_hash=excluded.input_hash
			                 THEN sleep_period_coverage.observed_at ELSE excluded.observed_at END,
			input_hash=excluded.input_hash,
			ingest_record_id=excluded.ingest_record_id
		WHERE $9::bigint IS NULL OR (
		  -- A history receipt only fills or replaces a history-or-absent
		  -- period: it never replaces a version written by an ordinary
		  -- receipt (or a direct write), whatever the receipt order. A
		  -- delayed or duplicated history retry therefore cannot undo a
		  -- live correction.
		  NOT (COALESCE((SELECT processing_kind FROM health_records WHERE id=$9),'') = 'history'
		       AND COALESCE((SELECT processing_kind FROM health_records WHERE id=sleep_period_coverage.ingest_record_id),'') <> 'history')
		  -- An ordinary period replaces a history one even when it is processed later.
		  AND ((COALESCE((SELECT processing_kind FROM health_records WHERE id=$9),'') <> 'history'
		        AND COALESCE((SELECT processing_kind FROM health_records WHERE id=sleep_period_coverage.ingest_record_id),'') = 'history')
		   OR (COALESCE((SELECT received_at FROM health_records WHERE id=sleep_period_coverage.ingest_record_id),
		            sleep_period_coverage.observed_at), COALESCE(sleep_period_coverage.ingest_record_id,0))
		  <= (COALESCE((SELECT received_at FROM health_records WHERE id=$9),excluded.observed_at),$9)))`,
		coverage.WakeDate, coverage.SourceEpoch, coverage.CaptureCompleteness, coverage.CoverageGeneration,
		coverage.CoveredIntervalStart, coverage.CoveredIntervalEnd, coverage.ObservedAt, coverage.InputHash, recordID,
	)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 || existingHash == coverage.InputHash {
		return false, tx.Commit(ctx)
	}
	// Old and new episodes of the night: the wake dates of both windows (and the coverage date) are dirty;
	// the causal repair from the dirty date to today covers every later date that reads the night.
	dirty := []string{coverage.WakeDate}
	oldDates, err := tx.Query(ctx, `SELECT DISTINCT wake_date FROM completed_sleep_episode WHERE wake_date=$1`, coverage.WakeDate)
	if err != nil {
		return false, err
	}
	for oldDates.Next() {
		var d string
		if err := oldDates.Scan(&d); err != nil {
			oldDates.Close()
			return false, err
		}
		dirty = append(dirty, d)
	}
	oldDates.Close()
	if err := oldDates.Err(); err != nil {
		return false, err
	}
	for _, episode := range episodes {
		dirty = append(dirty, episode.WakeDate)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM completed_sleep_episode WHERE wake_date=$1`, coverage.WakeDate); err != nil {
		return false, err
	}
	for _, episode := range episodes {
		if _, err := tx.Exec(ctx, `
			INSERT INTO completed_sleep_episode(
				episode_id,wake_date,start_at,end_at,source,source_epoch,input_hash,
				coverage_generation,capture_state,duration_assessment,observed_at
			) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			episode.EpisodeID, episode.WakeDate, episode.Start, episode.End, episode.Source,
			episode.SourceEpoch, episode.InputHash, episode.CoverageGeneration, episode.CaptureState,
			episode.DurationAssessment, episode.ObservedAt,
		); err != nil {
			return false, err
		}
	}
	if err := s.recordCacheDirtyWithHRVRepairsTx(ctx, tx, cacheState, dirty, nil); err != nil {
		return false, err
	}
	// The balance obligation commits with the period: a crash after this
	// commit leaves the journal entry for the next drain to recompute.
	if err := markSleepBalanceDirtyTx(ctx, tx, coverage.WakeDate); err != nil {
		return false, err
	}
	if sleepPeriodCommitHook != nil {
		if err := sleepPeriodCommitHook(coverage.WakeDate); err != nil {
			return false, err
		}
	}
	if err := s.commitBriefingWrite(ctx, tx); err != nil {
		return false, err
	}
	return true, nil
}

// sleepPeriodCommitHook lets tests fail a period write just before its commit.
// It is nil in production.
var sleepPeriodCommitHook func(wakeDate string) error

// SetSleepPeriodCommitHookForTest installs a hook that runs inside the period
// transaction before commit; a returned error rolls the period back. Tests in
// other packages use it to simulate a transient write failure. It returns a
// restore function.
func SetSleepPeriodCommitHookForTest(hook func(wakeDate string) error) func() {
	previous := sleepPeriodCommitHook
	sleepPeriodCommitHook = hook
	return func() { sleepPeriodCommitHook = previous }
}

func (s *DB) SaveSleepGoal(ctx context.Context, goal health.SleepGoal, now time.Time) error {
	if err := validateSleepGoalsForStorage([]health.SleepGoal{goal}); err != nil {
		return err
	}
	if now.IsZero() {
		return fmt.Errorf("sleep goal requires an update timestamp")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		INSERT INTO sleep_goal(effective_date,goal_hours,version,created_at,updated_at)
		VALUES($1,$2,$3,$4,$4)
		ON CONFLICT(effective_date) DO UPDATE SET
			goal_hours=excluded.goal_hours,
			version=excluded.version,
			updated_at=excluded.updated_at
		WHERE sleep_goal.goal_hours IS DISTINCT FROM excluded.goal_hours
			OR sleep_goal.version IS DISTINCT FROM excluded.version`,
		goal.EffectiveDate, goal.Hours, goal.Version, now.UTC())
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		// The hourly energy reads the goal as sleep need from its effective date
		// on (grid_energy.go). Repair from that date, or from the start of the
		// unsettled week when it is older: settled days are not rewritten.
		today := now.In(s.reportTZLocationContext(ctx)).Format(isoDate)
		from := goal.EffectiveDate
		if cutoff := subtractDays(today, gridSettledDays); from < cutoff {
			from = cutoff
		}
		if from <= today {
			if err := s.MarkCacheDirtyTx(ctx, tx, []string{from}); err != nil {
				return fmt.Errorf("mark sleep goal dates dirty: %w", err)
			}
		}
		// Saved balance snapshots are served as they are (grid rule 6), so
		// every snapshot from the effective date on is recomputed by the
		// balance journal drain, the settled ones included. The cache journal
		// lock above is taken first, as in a period write.
		if goal.EffectiveDate <= today {
			if err := markSleepBalanceDirtyFromTx(ctx, tx, goal.EffectiveDate, today); err != nil {
				return fmt.Errorf("mark sleep goal balances dirty: %w", err)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		s.briefingEpoch.Add(1)
	}
	return nil
}

func (s *DB) GetEffectiveSleepGoal(ctx context.Context, date string) (*health.SleepGoal, error) {
	var goal health.SleepGoal
	err := s.pool.QueryRow(ctx, `
		SELECT effective_date,goal_hours,version
		  FROM `+s.productArchiveRelation(ctx, "sleep_goal", "tenant_native_sleep_goal_v1")+` WHERE effective_date <= $1
		 ORDER BY effective_date DESC LIMIT 1`, date).Scan(&goal.EffectiveDate, &goal.Hours, &goal.Version)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &goal, nil
}

// SleepDurationBalanceForDisplay reads the saved snapshot of the date (written by
// the grid pass, grid rule 6, by the balance journal drain and by a goal
// change). Without a snapshot of the current algorithm it computes the same
// response without writing anything.
func (s *DB) SleepDurationBalanceForDisplay(ctx context.Context, wakeDate string, now time.Time) (health.SleepDurationBalance, error) {
	if s.profileGraphSchema == "" {
		stored, current, err := s.storedSleepDurationBalance(ctx, wakeDate)
		if err != nil {
			return health.SleepDurationBalance{}, err
		}
		if current {
			return *stored, nil
		}
	}
	return s.reconcileSleepDurationBalance(ctx, wakeDate, now, false)
}

func (s *DB) ReconcileSleepDurationBalance(ctx context.Context, wakeDate string, now time.Time) (health.SleepDurationBalance, error) {
	return s.reconcileSleepDurationBalance(ctx, wakeDate, now, true)
}

// sleepBalanceSaveAttempts bounds the recomputations of one snapshot whose
// inputs keep changing while it is being computed.
const sleepBalanceSaveAttempts = 3

// sleepBalanceBeforeSaveHook lets tests pause a computed snapshot before its
// fenced save. It is nil in production.
var sleepBalanceBeforeSaveHook func(wakeDate string)

// SetSleepBalanceBeforeSaveHookForTest installs the pause hook and returns a
// restore function.
func SetSleepBalanceBeforeSaveHookForTest(hook func(wakeDate string)) func() {
	previous := sleepBalanceBeforeSaveHook
	sleepBalanceBeforeSaveHook = hook
	return func() { sleepBalanceBeforeSaveHook = previous }
}

type sleepBalanceComputation struct {
	result   health.SleepDurationBalance
	goals    []health.SleepGoal
	coverage []health.SleepBalanceCoverage
	episodes []health.CompletedSleepEpisode
	loc      *time.Location
	// generation is the period-change generation of the balance journal in
	// the same snapshot as the inputs.
	generation uint64
}

// reconcileSleepDurationBalance computes a snapshot on one repeatable-read
// transaction and saves it in a second, fenced transaction. The save locks
// the balance journal row, which every period write also locks before it
// commits, and saves only when no period changed since the inputs were read.
// Otherwise it recomputes. Without the fence a reader could save a snapshot
// computed from a period that a correction replaced and a drain already
// handled, leaving a stale snapshot behind a cleared obligation.
func (s *DB) reconcileSleepDurationBalance(ctx context.Context, wakeDate string, now time.Time, persist bool) (health.SleepDurationBalance, error) {
	if _, nested := s.pool.(*cacheTransaction); nested {
		return s.reconcileSleepDurationBalanceInUnit(ctx, wakeDate, now, persist)
	}
	for attempt := 1; ; attempt++ {
		computed, err := s.computeSleepDurationBalance(ctx, wakeDate, persist)
		if err != nil || !persist {
			return computed.result, err
		}
		if sleepBalanceBeforeSaveHook != nil {
			sleepBalanceBeforeSaveHook(wakeDate)
		}
		saved, err := s.saveSleepDurationBalanceIfCurrent(ctx, computed, now)
		if err != nil {
			return health.SleepDurationBalance{}, err
		}
		if saved {
			return computed.result, nil
		}
		if attempt == sleepBalanceSaveAttempts {
			return health.SleepDurationBalance{}, fmt.Errorf("sleep balance %s: periods kept changing during %d computations", wakeDate, attempt)
		}
	}
}

func (s *DB) computeSleepDurationBalance(ctx context.Context, wakeDate string, persist bool) (sleepBalanceComputation, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return sleepBalanceComputation{}, err
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}, profileGraphSchema: s.profileGraphSchema}
	var generation uint64
	if persist {
		if generation, err = readSleepBalanceGeneration(ctx, tx); err != nil {
			return sleepBalanceComputation{}, err
		}
	}
	computed, err := unit.computeSleepDurationBalanceInUnit(ctx, wakeDate)
	if err != nil {
		return sleepBalanceComputation{}, err
	}
	computed.generation = generation
	return computed, tx.Commit(ctx)
}

func (s *DB) saveSleepDurationBalanceIfCurrent(ctx context.Context, computed sleepBalanceComputation, now time.Time) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	state, err := lockSleepBalanceDirty(ctx, tx)
	if err != nil {
		return false, err
	}
	if state.Generation != computed.generation {
		return false, nil
	}
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}, profileGraphSchema: s.profileGraphSchema}
	if err := unit.saveSleepDurationBalanceSnapshot(ctx, computed.result, computed.goals, computed.coverage, computed.episodes, computed.loc, now); err != nil {
		return false, err
	}
	return true, s.commitBriefingWrite(ctx, tx)
}

// reconcileSleepDurationBalanceInUnit computes and saves inside the caller's
// cache transaction (read committed). It first locks the balance journal
// row, so no period write commits between its reads and its save.
func (s *DB) reconcileSleepDurationBalanceInUnit(ctx context.Context, wakeDate string, now time.Time, persist bool) (health.SleepDurationBalance, error) {
	if persist {
		if unit, ok := s.pool.(*cacheTransaction); ok {
			if _, err := lockSleepBalanceDirty(ctx, unit); err != nil {
				return health.SleepDurationBalance{}, err
			}
		}
	}
	computed, err := s.computeSleepDurationBalanceInUnit(ctx, wakeDate)
	if err != nil {
		return health.SleepDurationBalance{}, err
	}
	if persist {
		if err := s.saveSleepDurationBalanceSnapshot(ctx, computed.result, computed.goals, computed.coverage, computed.episodes, computed.loc, now); err != nil {
			return health.SleepDurationBalance{}, err
		}
	}
	return computed.result, nil
}

func (s *DB) computeSleepDurationBalanceInUnit(ctx context.Context, wakeDate string) (sleepBalanceComputation, error) {
	loc := s.reportTZLocation()
	endDay, err := time.ParseInLocation("2006-01-02", wakeDate, loc)
	if err != nil {
		return sleepBalanceComputation{}, fmt.Errorf("invalid balance wake date: %w", err)
	}
	windowStart := endDay.AddDate(0, 0, -(health.SleepDurationBalanceWindowDays - 1)).Format("2006-01-02")
	goals, err := s.listSleepGoals(ctx, wakeDate)
	if err != nil {
		return sleepBalanceComputation{}, err
	}
	coverage, err := s.listSleepPeriodCoverage(ctx, windowStart, wakeDate)
	if err != nil {
		return sleepBalanceComputation{}, err
	}
	if coverage, err = s.withFinishedNights(ctx, windowStart, wakeDate, coverage); err != nil {
		return sleepBalanceComputation{}, err
	}
	episodes, err := s.listCompletedSleepEpisodes(ctx, windowStart, wakeDate, loc)
	if err != nil {
		return sleepBalanceComputation{}, err
	}
	if episodes, err = s.periodsOfLeadingDevice(ctx, windowStart, wakeDate, loc, episodes); err != nil {
		return sleepBalanceComputation{}, err
	}
	result, err := calculateSleepDurationBalanceSQL(ctx, s, wakeDate, goals, coverage, episodes, loc)
	if err != nil {
		return sleepBalanceComputation{}, err
	}
	return sleepBalanceComputation{result: result, goals: goals, coverage: coverage, episodes: episodes, loc: loc}, nil
}

func calculateSleepDurationBalanceSQL(ctx context.Context, db *DB, wakeDate string, goals []health.SleepGoal, coverage []health.SleepBalanceCoverage, episodes []health.CompletedSleepEpisode, loc *time.Location) (health.SleepDurationBalance, error) {
	if goals == nil {
		goals = []health.SleepGoal{}
	}
	if coverage == nil {
		coverage = []health.SleepBalanceCoverage{}
	}
	if episodes == nil {
		episodes = []health.CompletedSleepEpisode{}
	}
	inputs, err := json.Marshal(map[string]any{
		"wake_date": wakeDate, "zone": loc.String(), "goals": goals,
		"coverage": coverage, "episodes": episodes,
	})
	if err != nil {
		return health.SleepDurationBalance{}, err
	}
	periodSQL := dbtmetrics.SleepBalancePeriodSQL("balance_capture", "balance_goal", "balance_coverage", "balance_episode")
	windowSQL := dbtmetrics.SleepBalanceWindowSQL("balance_periods")
	query := `with input as (select $1::jsonb as inputs),
	balance_capture as (
	  select 1::integer as profile,'display'::text as capture,(inputs->>'wake_date')::date as wake_date,
	         inputs->>'zone' as zone,inputs from input
	), balance_goal as (
	  select c.profile,c.capture,g."EffectiveDate" as effective_date,g."Hours" as hours from balance_capture c
	  cross join lateral jsonb_to_recordset(c.inputs->'goals') g("EffectiveDate" date,"Hours" float8)
	), balance_coverage as (
	  select c.profile,c.capture,k."WakeDate" as period_day,k."CaptureState" as state from balance_capture c
	  cross join lateral jsonb_to_recordset(c.inputs->'coverage') k("WakeDate" date,"CaptureState" text)
	), balance_episode as (
	  select c.profile,c.capture,e."ID" as id,e."Start" as start_at,e."End" as end_at,
	         e."DurationAssessment" as assessment from balance_capture c
	  cross join lateral jsonb_to_recordset(c.inputs->'episodes') e("ID" text,"Start" timestamptz,"End" timestamptz,"DurationAssessment" text)
	), balance_periods as (` + periodSQL + `), balance_window as (` + windowSQL + `)
	select w.wake_date::text,w.window_start_date::text,w.calculated_through,w.state,w.confidence,
	       coalesce(w.incomplete_reason,''),coalesce(w.last_complete_date::text,''),w.balance_hours,
	       coalesce((select jsonb_agg(jsonb_build_object(
	          'WakeDate',p.period_day::text,'Start',p.starts_at,'End',p.ends_at,
	          'GoalHours',p.goal_hours,'GoalSource',p.goal_source,'TotalSleepHours',p.total_hours,'DeltaHours',p.total_hours-p.goal_hours,
	          'CaptureState',p.coverage,'DurationAssessment',p.assessment) order by p.period_day)
	          from balance_periods p where p.reason is null),'[]'::jsonb),
	       w.goal_source,w.measured_periods,w.required_periods
	  from balance_window w`
	var result health.SleepDurationBalance
	var periods []byte
	if err := db.pool.QueryRow(ctx, query, json.RawMessage(inputs)).Scan(
		&result.WakeDate, &result.WindowStartDate, &result.CalculatedThrough, &result.State,
		&result.Confidence, &result.IncompleteReason, &result.LastCompleteDate, &result.BalanceHours, &periods,
		&result.GoalSource, &result.MeasuredPeriods, &result.RequiredPeriods,
	); err != nil {
		return health.SleepDurationBalance{}, err
	}
	if err := json.Unmarshal(periods, &result.Periods); err != nil {
		return health.SleepDurationBalance{}, fmt.Errorf("decode sleep balance periods: %w", err)
	}
	// PostgreSQL returns absolute instants; retain the previous public contract
	// by presenting the tenant-local wall clock and zone on the response.
	result.CalculatedThrough = result.CalculatedThrough.In(loc)
	for i := range result.Periods {
		result.Periods[i].Start = result.Periods[i].Start.In(loc)
		result.Periods[i].End = result.Periods[i].End.In(loc)
	}
	return result, nil
}

func (s *DB) listSleepGoals(ctx context.Context, through string) ([]health.SleepGoal, error) {
	rows, err := s.pool.Query(ctx, `SELECT effective_date,goal_hours,version FROM sleep_goal WHERE effective_date <= $1 ORDER BY effective_date`, through)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var goals []health.SleepGoal
	for rows.Next() {
		var goal health.SleepGoal
		if err := rows.Scan(&goal.EffectiveDate, &goal.Hours, &goal.Version); err != nil {
			return nil, err
		}
		goals = append(goals, goal)
	}
	return goals, rows.Err()
}

func (s *DB) listSleepPeriodCoverage(ctx context.Context, from, through string) ([]health.SleepBalanceCoverage, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT wake_date,capture_completeness,coverage_generation
		  FROM sleep_period_coverage
		 WHERE wake_date >= $1 AND wake_date <= $2
		 ORDER BY wake_date`, from, through)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var coverage []health.SleepBalanceCoverage
	for rows.Next() {
		var value health.SleepBalanceCoverage
		if err := rows.Scan(&value.WakeDate, &value.CaptureState, &value.CoverageGeneration); err != nil {
			return nil, err
		}
		coverage = append(coverage, value)
	}
	return coverage, rows.Err()
}

func (s *DB) listCompletedSleepEpisodes(ctx context.Context, from, through string, loc *time.Location) ([]health.CompletedSleepEpisode, error) {
	startDay, err := time.ParseInLocation("2006-01-02", from, loc)
	if err != nil {
		return nil, err
	}
	endDay, err := time.ParseInLocation("2006-01-02", through, loc)
	if err != nil {
		return nil, err
	}
	windowStart := time.Date(startDay.Year(), startDay.Month(), startDay.Day()-1, 12, 0, 0, 0, loc)
	windowEnd := time.Date(endDay.Year(), endDay.Month(), endDay.Day(), 12, 0, 0, 0, loc)
	rows, err := s.pool.Query(ctx, `
		SELECT episode_id,start_at,end_at,source,source_epoch,input_hash,coverage_generation,capture_state,duration_assessment
		  FROM completed_sleep_episode
		 WHERE end_at > $1 AND start_at < $2
		 ORDER BY start_at,episode_id`, windowStart, windowEnd)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var episodes []health.CompletedSleepEpisode
	for rows.Next() {
		var episode health.CompletedSleepEpisode
		if err := rows.Scan(&episode.ID, &episode.Start, &episode.End, &episode.Source, &episode.SourceEpoch,
			&episode.InputHash, &episode.CoverageGeneration, &episode.CaptureState, &episode.DurationAssessment); err != nil {
			return nil, err
		}
		episodes = append(episodes, episode)
	}
	return episodes, rows.Err()
}

func (s *DB) saveSleepDurationBalanceSnapshot(ctx context.Context, result health.SleepDurationBalance, goals []health.SleepGoal, coverage []health.SleepBalanceCoverage, episodes []health.CompletedSleepEpisode, loc *time.Location, now time.Time) error {
	if now.IsZero() {
		return fmt.Errorf("sleep duration balance requires a calculation timestamp")
	}
	inputHash, err := sleepDurationBalanceInputHash(loc, goals, coverage, episodes)
	if err != nil {
		return err
	}
	periods, err := json.Marshal(result.Periods)
	if err != nil {
		return fmt.Errorf("marshal sleep duration balance periods: %w", err)
	}
	_, err = withDecisionJournal(ctx, s, func(db *DB, journal bool) (struct{}, error) {
		args := []any{result.WakeDate, result.WindowStartDate, result.CalculatedThrough, result.State, result.Confidence,
			result.IncompleteReason, result.LastCompleteDate, result.BalanceHours, json.RawMessage(periods), inputHash, SleepDurationBalanceAlgorithmVersion, now.UTC(), result.GoalSource, result.MeasuredPeriods}
		sql := ""
		if journal {
			packet, err := json.Marshal(map[string]any{"wake_date": result.WakeDate, "zone": loc.String(), "goals": goals,
				"coverage": coverage, "episodes": episodes})
			if err != nil {
				return struct{}{}, err
			}
			observed, err := json.Marshal(result)
			if err != nil {
				return struct{}{}, err
			}
			args = append(args, json.RawMessage(packet), json.RawMessage(observed))
			sql = `with decision_packets as (select 'sleep_balance'::text as metric,$1::text as decision_key,
            2 as formula_version,$15::jsonb as inputs,$16::jsonb as result)` + decisionJournalInsertSQL
		}
		_, err := db.pool.Exec(ctx, sql+`
		INSERT INTO sleep_duration_balance_snapshot(
			wake_date,window_start_date,calculated_through,state,confidence,incomplete_reason,
			last_complete_date,balance_hours,periods,input_hash,algorithm_version,calculated_at,goal_source,measured_periods
		) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
		ON CONFLICT(wake_date) DO UPDATE SET
			window_start_date=excluded.window_start_date,
			calculated_through=excluded.calculated_through,
			state=excluded.state,
			confidence=excluded.confidence,
			incomplete_reason=excluded.incomplete_reason,
			last_complete_date=excluded.last_complete_date,
			balance_hours=excluded.balance_hours,
			periods=excluded.periods,
			input_hash=excluded.input_hash,
			algorithm_version=excluded.algorithm_version,
			calculated_at=excluded.calculated_at,
			goal_source=excluded.goal_source,
			measured_periods=excluded.measured_periods
		WHERE sleep_duration_balance_snapshot.input_hash IS DISTINCT FROM excluded.input_hash
			OR sleep_duration_balance_snapshot.algorithm_version IS DISTINCT FROM excluded.algorithm_version
            OR sleep_duration_balance_snapshot.calculated_through IS DISTINCT FROM excluded.calculated_through`, args...)
		return struct{}{}, err
	})
	return err
}

func validateSleepPeriodCoverageCommitment(coverage SleepPeriodCoverageCommitment, loc *time.Location) error {
	if coverage.WakeDate == "" || coverage.SourceEpoch == "" || coverage.CoverageGeneration == "" || coverage.InputHash == "" || coverage.ObservedAt.IsZero() || !coverage.CoveredIntervalEnd.After(coverage.CoveredIntervalStart) {
		return fmt.Errorf("invalid sleep period coverage")
	}
	if coverage.CaptureCompleteness != health.SleepBalanceCoverageComplete {
		return fmt.Errorf("sleep period coverage must be complete")
	}
	if loc == nil {
		return fmt.Errorf("sleep period coverage requires tenant timezone")
	}
	wakeDate, err := time.ParseInLocation("2006-01-02", coverage.WakeDate, loc)
	if err != nil {
		return fmt.Errorf("parse sleep period coverage wake date: %w", err)
	}
	expectedEnd := time.Date(wakeDate.Year(), wakeDate.Month(), wakeDate.Day(), 12, 0, 0, 0, loc)
	expectedStart := expectedEnd.AddDate(0, 0, -1)
	if !coverage.CoveredIntervalStart.Equal(expectedStart) || !coverage.CoveredIntervalEnd.Equal(expectedEnd) {
		return fmt.Errorf("sleep period coverage must match the tenant-local noon-to-noon window")
	}
	return nil
}

func sleepPeriodSnapshotInputHash(coverage SleepPeriodCoverageCommitment, episodes []CompletedSleepEpisodeCommitment) (string, error) {
	hashes := make([]string, len(episodes))
	for index, episode := range episodes {
		if episode.InputHash == "" {
			return "", fmt.Errorf("completed sleep episode requires input hash")
		}
		hashes[index] = episode.InputHash
	}
	sort.Strings(hashes)
	payload, err := json.Marshal(struct {
		CoverageHash  string
		EpisodeHashes []string
	}{CoverageHash: coverage.InputHash, EpisodeHashes: hashes})
	if err != nil {
		return "", fmt.Errorf("encode sleep period snapshot input: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(payload)), nil
}

func validateCompletedSleepEpisodeCommitments(coverage SleepPeriodCoverageCommitment, episodes []CompletedSleepEpisodeCommitment) error {
	ordered := append([]CompletedSleepEpisodeCommitment(nil), episodes...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Start.Equal(ordered[j].Start) {
			return ordered[i].EpisodeID < ordered[j].EpisodeID
		}
		return ordered[i].Start.Before(ordered[j].Start)
	})
	for index, episode := range ordered {
		if episode.EpisodeID == "" || episode.WakeDate != coverage.WakeDate || episode.Source == "" || episode.SourceEpoch != coverage.SourceEpoch || episode.InputHash == "" || episode.CoverageGeneration != coverage.CoverageGeneration || episode.CaptureState != health.SleepBalanceCoverageComplete || episode.ObservedAt.IsZero() || !episode.End.After(episode.Start) {
			return fmt.Errorf("invalid completed sleep episode")
		}
		if episode.Start.Before(coverage.CoveredIntervalStart) || episode.End.After(coverage.CoveredIntervalEnd) {
			return fmt.Errorf("completed sleep episode lies outside its covered period")
		}
		if episode.DurationAssessment != health.NightDurationPlausible && episode.DurationAssessment != health.NightDurationOutlier {
			return fmt.Errorf("invalid completed sleep episode duration assessment")
		}
		if index > 0 && episode.Start.Before(ordered[index-1].End) {
			return fmt.Errorf("completed sleep episodes overlap")
		}
	}
	return nil
}

func validateSleepGoalsForStorage(goals []health.SleepGoal) error {
	seen := make(map[string]struct{}, len(goals))
	for _, goal := range goals {
		if err := health.ValidateSleepGoal(goal); err != nil {
			return err
		}
		if _, duplicate := seen[goal.EffectiveDate]; duplicate {
			return fmt.Errorf("duplicate sleep goal effective date %q", goal.EffectiveDate)
		}
		seen[goal.EffectiveDate] = struct{}{}
	}
	return nil
}

func sleepDurationBalanceInputHash(loc *time.Location, goals []health.SleepGoal, coverage []health.SleepBalanceCoverage, episodes []health.CompletedSleepEpisode) (string, error) {
	orderedGoals := append([]health.SleepGoal(nil), goals...)
	orderedCoverage := append([]health.SleepBalanceCoverage(nil), coverage...)
	orderedEpisodes := append([]health.CompletedSleepEpisode(nil), episodes...)
	sort.Slice(orderedGoals, func(i, j int) bool { return orderedGoals[i].EffectiveDate < orderedGoals[j].EffectiveDate })
	sort.Slice(orderedCoverage, func(i, j int) bool { return orderedCoverage[i].WakeDate < orderedCoverage[j].WakeDate })
	sort.Slice(orderedEpisodes, func(i, j int) bool { return orderedEpisodes[i].ID < orderedEpisodes[j].ID })
	payload, err := json.Marshal(struct {
		Zone     string
		Goals    []health.SleepGoal
		Coverage []health.SleepBalanceCoverage
		Episodes []health.CompletedSleepEpisode
		Version  string
	}{loc.String(), orderedGoals, orderedCoverage, orderedEpisodes, SleepDurationBalanceAlgorithmVersion})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(payload)), nil
}

// ReconcileSleepDurationBalancesAfter recalculates every date from fromDate
// through throughDate (a full suffix, e.g. for a goal correction, which
// applies to every later period). Period corrections use
// ReconcileDirtySleepBalances, which only recomputes the affected [D, D+13]
// output windows. It deliberately stops at
// throughDate supplied by the caller; no fabricated future state.
func (s *DB) ReconcileSleepDurationBalancesAfter(ctx context.Context, fromDate, throughDate string, now time.Time) error {
	loc := s.reportTZLocation()
	start, err := time.ParseInLocation("2006-01-02", fromDate, loc)
	if err != nil {
		return err
	}
	through, err := time.ParseInLocation("2006-01-02", throughDate, loc)
	if err != nil {
		return err
	}
	if IsBeforeEarliestPlausibleHealthDate(fromDate) {
		// Never walk decades of empty days. Both bounds were validated first.
		if start, err = time.ParseInLocation("2006-01-02", EarliestPlausibleHealthDate, loc); err != nil {
			return err
		}
	}
	for day := start; !day.After(through); day = day.AddDate(0, 0, 1) {
		if _, err := s.ReconcileSleepDurationBalance(ctx, day.Format("2006-01-02"), now); err != nil {
			return err
		}
	}
	return nil
}

// StaleSleepBalanceResult counts one ReconcileStaleSleepDurationBalances run.
type StaleSleepBalanceResult struct {
	Stale      int // distinct wake dates whose snapshot has another algorithm version
	Reconciled int
	Failed     int
}

// ReconcileStaleSleepDurationBalances rewrites, once, every snapshot row whose
// algorithm_version differs from the current one. It only upgrades existing
// rows (no new dates) through the ordinary per-date reconcile, each in its own
// short transaction. A failing date is logged and skipped; the rewrite sets the
// current version, so a reconciled row is never selected again, while a failed
// one is retried on the next startup. Stops when ctx is cancelled.
func (s *DB) ReconcileStaleSleepDurationBalances(ctx context.Context, now time.Time) (StaleSleepBalanceResult, error) {
	var res StaleSleepBalanceResult
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT wake_date FROM sleep_duration_balance_snapshot
		WHERE algorithm_version IS DISTINCT FROM $1 ORDER BY wake_date`, SleepDurationBalanceAlgorithmVersion)
	if err != nil {
		return res, err
	}
	var dates []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			return res, err
		}
		dates = append(dates, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	res.Stale = len(dates)
	for _, d := range dates {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if _, err := s.ReconcileSleepDurationBalance(ctx, d, now); err != nil {
			res.Failed++
			log.Printf("[QUALITY] stale sleep balance reconcile %s: %v", d, err)
			continue
		}
		res.Reconciled++
	}
	return res, nil
}

// SleepDurationBalanceSnapshot is the persisted, client-safe representation.
// It contains no hidden physiological inference: nil BalanceHours means fewer
// than the required measured periods are available.
type SleepDurationBalanceSnapshot = health.SleepDurationBalance

func (s *DB) GetSleepDurationBalance(ctx context.Context, wakeDate string) (*SleepDurationBalanceSnapshot, error) {
	result, _, err := s.storedSleepDurationBalance(ctx, wakeDate)
	return result, err
}

// storedSleepDurationBalance reads the saved snapshot; current reports whether
// it was written by the current algorithm.
func (s *DB) storedSleepDurationBalance(ctx context.Context, wakeDate string) (*SleepDurationBalanceSnapshot, bool, error) {
	var result health.SleepDurationBalance
	var periods []byte
	var algorithmVersion string
	err := s.pool.QueryRow(ctx, `
		SELECT wake_date,window_start_date,calculated_through,state,confidence,incomplete_reason,
		       last_complete_date,balance_hours,periods,goal_source,measured_periods,algorithm_version
		  FROM sleep_duration_balance_snapshot WHERE wake_date=$1`, wakeDate).
		Scan(&result.WakeDate, &result.WindowStartDate, &result.CalculatedThrough, &result.State, &result.Confidence,
			&result.IncompleteReason, &result.LastCompleteDate, &result.BalanceHours, &periods, &result.GoalSource, &result.MeasuredPeriods, &algorithmVersion)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, false, nil
		}
		return nil, false, err
	}
	// A row written by an earlier algorithm version has no coverage counts: its
	// measured_periods column holds the default 0, which is "not recorded", not
	// "0 of 14". Publish the counts only for rows of the current version; the
	// next reconcile rewrites the row.
	if algorithmVersion == SleepDurationBalanceAlgorithmVersion {
		result.RequiredPeriods = health.SleepDurationBalanceWindowDays
	} else {
		result.MeasuredPeriods, result.GoalSource = 0, ""
	}
	if err := json.Unmarshal(periods, &result.Periods); err != nil {
		return nil, false, fmt.Errorf("decode sleep duration balance periods: %w", err)
	}
	// The column is timestamptz: show it in the tenant zone, as computed.
	result.CalculatedThrough = result.CalculatedThrough.In(s.reportTZLocation())
	return &result, algorithmVersion == SleepDurationBalanceAlgorithmVersion, nil
}

func (s *DB) LatestSleepPeriodCoverageDate(ctx context.Context) (string, error) {
	var value string
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(MAX(wake_date),'') FROM sleep_period_coverage`).Scan(&value)
	return strings.TrimSpace(value), err
}
