package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// chronicLoadDayCell is one forward-window day as stored in the target
// coverage payload and fed to the chip_targets SQL.
type chronicLoadDayCell struct {
	Date             string   `json:"date"`
	Recovery         *float64 `json:"recovery_3d,omitempty"`
	BaselineM        *float64 `json:"baseline_mean,omitempty"`
	BaselineSD       *float64 `json:"baseline_sd,omitempty"`
	Z                *float64 `json:"z,omitempty"`
	Breach           bool     `json:"breach"`
	RecoveryObserved bool     `json:"recovery_observed"`
	AcuteOR          int      `json:"acute_or"`
	AcuteObserved    bool     `json:"acute_observed"`
}

type chronicLoadForward struct {
	cells                                   []chronicLoadDayCell
	breachCount, acuteCount                 int
	observedRecoveryDays, observedAcuteDays int
}

// chronicLoadForwardWindow evaluates forward days t+1..t+14 from preloaded
// Recovery and Acute Risk rows. Each candidate day is scored against an EWMA45
// baseline built from values strictly before that day (windowStatsBefore).
// Shared by the per-date writer and the batched range writer.
func chronicLoadForwardWindow(
	t time.Time,
	epochStart string,
	recoveryByDate map[string]recoveryRolling3dRow,
	recoveryLookup DailyValueLookup,
	acuteOrByDate map[string]int,
) chronicLoadForward {
	fw := chronicLoadForward{cells: make([]chronicLoadDayCell, 0, health.ChronicLoadForwardWindowDays)}
	for i := 1; i <= health.ChronicLoadForwardWindowDays; i++ {
		c := t.AddDate(0, 0, i)
		ds := c.Format(isoDate)
		cell := chronicLoadDayCell{Date: ds}

		// A row in acuteOrByDate means Acute Risk eligibly evaluated that
		// day (LoadAcuteOrEventRows filters to eligible=TRUE), so its
		// presence is enough to count the day as observed.
		if v, ok := acuteOrByDate[ds]; ok {
			cell.AcuteOR = v
			cell.AcuteObserved = true
			fw.observedAcuteDays++
			if v == 1 {
				fw.acuteCount++
			}
		}

		row, hasRow := recoveryByDate[ds]
		if !hasRow || !row.Eligible || row.Value == nil {
			fw.cells = append(fw.cells, cell)
			continue
		}
		cell.RecoveryObserved = true
		fw.observedRecoveryDays++
		cell.Recovery = ptrFloat(*row.Value)
		mean, sd, _ := windowStatsBefore(c, health.ChronicLoadBaselineWindowDays, epochStart, recoveryLookup)
		cell.BaselineM = mean
		cell.BaselineSD = sd
		if z := zScoreOrNil(*row.Value, mean, sd); z != nil {
			cell.Z = z
			if *z < health.ChronicLoadDeteriorationZThreshold {
				cell.Breach = true
				fw.breachCount++
			}
		}
		fw.cells = append(fw.cells, cell)
	}
	return fw
}

func chronicLoadWarmupCoverage(pairedCount int) json.RawMessage {
	return mustMarshal(map[string]any{
		"paired_count":      pairedCount,
		"warmup_min_paired": health.ChronicLoadWarmupMinPaired,
		"reason_detail":     "eligible Recovery rolling_3d count below warmup threshold within current source_epoch",
	})
}

func chronicLoadCoverage(fw chronicLoadForward, cfg health.ChronicLoadConfig) json.RawMessage {
	missingRecoveryDays := health.ChronicLoadForwardWindowDays - fw.observedRecoveryDays
	missingAcuteDays := health.ChronicLoadForwardWindowDays - fw.observedAcuteDays
	return mustMarshal(map[string]any{
		"forward_window_days":       health.ChronicLoadForwardWindowDays,
		"breach_count":              fw.breachCount,
		"breach_threshold":          cfg.MinBreachDays,
		"breach_z_threshold":        health.ChronicLoadDeteriorationZThreshold,
		"observed_recovery_days":    fw.observedRecoveryDays,
		"missing_recovery_days":     missingRecoveryDays,
		"max_possible_breaches":     fw.breachCount + missingRecoveryDays,
		"acute_or_count":            fw.acuteCount,
		"acute_density_threshold":   cfg.MinAcuteDensity,
		"observed_acute_days":       fw.observedAcuteDays,
		"missing_acute_days":        missingAcuteDays,
		"max_possible_acute_events": fw.acuteCount + missingAcuteDays,
		"per_day":                   fw.cells,
	})
}

// errChronicCommitUnknown marks a chunk whose commit outcome is unknown. The
// range stops there instead of replaying: the caller gets the confirmed prefix
// count and an explicit error.
var errChronicCommitUnknown = errors.New("chronic load chunk commit outcome unknown")

// chronicRangeFallbacks counts chunks that fell back to the per-date path. Tests
// use it to prove a run completed on the batched path.
var chronicRangeFallbacks atomic.Int64

// chronicRangeChunkDates bounds the payload of one batched statement. A range
// of up to this many dates is written with a fixed number of statements, and
// each chunk is published atomically. A var only so tests can lower it.
var chronicRangeChunkDates = 1024

var chronicRangeKinds = []string{TargetKindChronicLabel, TargetKindChronicAcuteDensity}

type chronicRangeDate struct {
	t                       time.Time
	date, epoch, epochStart string
	warm                    bool
	paired                  int
	cov                     json.RawMessage
	features                []byte
	replayInputs            json.RawMessage
	targetDays              json.RawMessage
	baselineDays            map[string]json.RawMessage // by target kind
	labels                  map[string]targetWriteSpec
	baselines               map[string]naiveBaselineRow
}

// backfillChronicLoadRange computes and writes the range chunk by chunk. Each
// chunk runs in its own transaction (a savepoint when the caller already holds
// one): one target evaluation, one baseline evaluation, three upserts and one
// feature replay. Every number still comes from the same dbt-derived SQL as the
// per-date path; this function only batches cases and reproduces the order in
// which per-date state evolved.
//
// It returns the rows written and the first date that is NOT committed (and a
// non-nil fatal error when a commit outcome is unknown: no replay then). A
// failed chunk is rolled back completely (writes and decision receipts), the
// prior-label maps keep the state of the last committed chunk, and the caller
// replays only [resume, to] through the per-date path, which owns the
// historical partial-write and first-error semantics.
func (s *DB) backfillChronicLoadRange(
	fromT, toT time.Time,
	epochs *sourceEpochRunCache,
	cfg health.ChronicLoadConfig,
	recoveryByDate map[string]recoveryRolling3dRow,
	recoveryLookup DailyValueLookup,
	acute map[string]int,
	priorChronic, priorAcuteDensity map[string]int,
	archByDate map[string]SleepArchitectureFeatureFields,
) (written int, resume time.Time, fatal error) {
	chunkFrom := fromT
	for !chunkFrom.After(toT) {
		chunkTo := chunkFrom.AddDate(0, 0, chronicRangeChunkDates-1)
		if chunkTo.After(toT) {
			chunkTo = toT
		}
		// Work on copies: the maps advance only when the chunk commits.
		chronic, density := cloneIntMap(priorChronic), cloneIntMap(priorAcuteDensity)
		n, err := s.writeChronicLoadChunk(chunkFrom, chunkTo, epochs, cfg, recoveryByDate, recoveryLookup, acute, chronic, density, archByDate)
		if err != nil && maintenanceFatalMarker(err) {
			// Includes a failed decision-journal or publication savepoint: the
			// unit's transaction is unusable, so neither replay nor retry applies.
			return written, chunkFrom, fmt.Errorf("BackfillChronicLoadSnapshots: chunk from %s: %w; %d rows confirmed before it", chunkFrom.Format(isoDate), err, written)
		}
		if err != nil && s.maintenanceUnit && (maintenanceRollbackConfirmed(err) ||
			errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
			// The runner owns the transaction and the gate. A confirmed rollback
			// or a deadline goes up so it can release the gate and retry smaller
			// with a fresh budget; replaying here would run inside the same unit.
			// Any other failure (a rejected optional decision receipt, say) keeps
			// the per-date replay below, which writes the snapshots and skips only
			// what cannot be stored, exactly as before chunking.
			return written, chunkFrom, fmt.Errorf("BackfillChronicLoadSnapshots: chunk from %s: %w", chunkFrom.Format(isoDate), err)
		}
		if err != nil {
			chronicRangeFallbacks.Add(1)
			log.Printf("chronic load range writer fell back to per-date path from %s: %v", chunkFrom.Format(isoDate), err)
			return written, chunkFrom, nil
		}
		for k, v := range chronic {
			priorChronic[k] = v
		}
		for k, v := range density {
			priorAcuteDensity[k] = v
		}
		written += n
		chunkFrom = chunkTo.AddDate(0, 0, 1)
	}
	return written, chunkFrom, nil
}

func cloneIntMap(m map[string]int) map[string]int {
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (s *DB) writeChronicLoadChunk(
	fromT, toT time.Time,
	epochs *sourceEpochRunCache,
	cfg health.ChronicLoadConfig,
	recoveryByDate map[string]recoveryRolling3dRow,
	recoveryLookup DailyValueLookup,
	acute map[string]int,
	priorChronic, priorAcuteDensity map[string]int,
	archByDate map[string]SleepArchitectureFeatureFields,
) (int, error) {
	ctx, cancel := longCtx()
	defer cancel()

	// Phase A (no database writes): everything that depends only on preloaded inputs.
	var plan []*chronicRangeDate
	for d := fromT; !d.After(toT); d = d.AddDate(0, 0, 1) {
		date := d.Format(isoDate)
		p := &chronicRangeDate{t: d, date: date}
		p.epoch, p.epochStart = epochs.resolve(date)
		if p.epoch == "" {
			return 0, fmt.Errorf("empty source_epoch for %s", date)
		}
		pairedCount := countEligibleRecoveryRows(d, p.epochStart, recoveryByDate)
		p.paired = pairedCount
		p.warm = pairedCount < health.ChronicLoadWarmupMinPaired
		var err error
		if p.features, err = json.Marshal(archByDate[date]); err != nil {
			return 0, fmt.Errorf("marshal chronic features %s: %w", date, err)
		}
		inputs := map[string]any{
			"epoch_start":     p.epochStart,
			"primary_days":    chipDays(d, ewmaWindowSlow, recoveryLookup),
			"date":            date,
			"sub_score":       SubScoreChronicLoad,
			"source_epoch":    p.epoch,
			"feature_version": chronicLoadFeatureVersion,
		}
		if p.replayInputs, err = json.Marshal(inputs); err != nil {
			return 0, fmt.Errorf("marshal replay inputs %s: %w", date, err)
		}
		p.targetDays = json.RawMessage("[]")
		if p.warm {
			p.cov = chronicLoadWarmupCoverage(pairedCount)
		} else {
			fw := chronicLoadForwardWindow(d, p.epochStart, recoveryByDate, recoveryLookup, acute)
			if p.targetDays, err = json.Marshal(fw.cells); err != nil {
				return 0, err
			}
			p.cov = chronicLoadCoverage(fw, cfg)
		}
		plan = append(plan, p)
	}

	// Phases B-D run atomically. A rollback also discards decision receipts,
	// so a failed chunk leaves exactly what the per-date replay will rebuild.
	_, nested := s.pool.(*cacheTransaction)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		if nested {
			// A failed SAVEPOINT may leave the caller's transaction aborted, so
			// the bare SQLSTATE must never read as a confirmed rollback.
			return 0, fmt.Errorf("%w: begin savepoint: %w", errChronicCommitUnknown, err)
		}
		return 0, err // nothing was sent
	}
	err = func() error {
		var pool storagePool
		if ct, ok := tx.(*cacheTransaction); ok {
			pool = ct
		} else {
			pool = &cacheTransaction{Tx: tx, ctx: ctx}
		}
		db := &DB{pool: pool, profileGraphSchema: s.profileGraphSchema}

		// Phase B: target labels for every date in one statement.
		if err := db.chronicRangeTargets(ctx, plan, cfg); err != nil {
			return err
		}

		// Phase C: replay the per-date evolution of the prior-label maps so
		// each baseline sees exactly the history the per-date writer would
		// have given it.
		for _, p := range plan {
			if !p.warm {
				if v := p.labels[TargetKindChronicLabel].Value; v != nil {
					priorChronic[p.date] = int(*v)
				}
				if v := p.labels[TargetKindChronicAcuteDensity].Value; v != nil {
					priorAcuteDensity[p.date] = int(*v)
				}
			}
			p.baselineDays = make(map[string]json.RawMessage, 2)
			for kind, m := range map[string]map[string]int{TargetKindChronicLabel: priorChronic, TargetKindChronicAcuteDensity: priorAcuteDensity} {
				m := m
				floor := ""
				if s.maintenanceUnit {
					floor = p.t.AddDate(0, 0, -90).Format(isoDate)
				}
				raw, err := json.Marshal(chipDays(p.t, ewmaLookbackDays(ewmaWindowAdaptive), func(day string) (*float64, bool) {
					label, ok := m[day]
					if day < floor {
						ok = false
					}
					value := float64(label)
					return &value, ok
				}))
				if err != nil {
					return err
				}
				p.baselineDays[kind] = raw
			}
		}
		if err := db.chronicRangeBaselines(ctx, plan); err != nil {
			return err
		}

		// Phase D: writes.
		return db.chronicRangeWrite(ctx, plan)
	}()
	if err != nil {
		// Statement or validation failure. The chunk is only known to be gone
		// once the rollback itself succeeds; otherwise a replay could race a
		// transaction that is still open or committed.
		if rbErr := tx.Rollback(context.Background()); rbErr != nil {
			return 0, fmt.Errorf("%w: rollback failed: %v (after: %w)", errChronicCommitUnknown, rbErr, err)
		}
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		// Inside a caller's transaction Commit is RELEASE SAVEPOINT: any failure
		// leaves the parent unusable, so it is never a confirmed rollback.
		// A top-level COMMIT is confirmed rolled back only by the shared
		// classifier (pgx's commit-rollback answer, 40001, 40P01); 40003, 08007,
		// transport errors and every other answer leave the outcome unknown, and
		// replaying could overwrite a newer writer.
		if !nested && commitKnownRolledBack(err) {
			return 0, err
		}
		return 0, fmt.Errorf("%w: commit: %w", errChronicCommitUnknown, err)
	}
	return len(plan), nil
}

const chronicRangeTargetsSQL = `with cases as (
	select c.dt, c.paired, c.days from jsonb_to_recordset($2::jsonb) as c(dt text, paired int, days jsonb)
), selected as (
	select c.dt||'/'||kind as case_id,$1::text as sub_score,c.dt::date as target_date,
	null::date as latest_sleep,c.paired as paired_count,
	case when kind='chronic_acute_density' then $4::int else $3::int end as breach_threshold,
	coalesce((select jsonb_agg(d || jsonb_build_object('observed',
		coalesce((d->>'recovery_observed')::bool,(d->>'observed')::bool,
		         d->>'hrv' is not null or d->>'rhr' is not null)))
		from jsonb_array_elements(c.days) d),'[]'::jsonb) as days,
	kind as target_kind from cases c cross join unnest($5::text[]) kind
), outcomes as (` + "\n" // macro appended at use

func (s *DB) chronicRangeTargets(ctx context.Context, plan []*chronicRangeDate, cfg health.ChronicLoadConfig) error {
	type tcase struct {
		D      string          `json:"dt"`
		Paired int             `json:"paired"`
		Days   json.RawMessage `json:"days"`
	}
	cases := make([]tcase, len(plan))
	for i, p := range plan {
		cases[i] = tcase{D: p.date, Paired: p.paired, Days: p.targetDays}
	}
	payload, err := json.Marshal(cases)
	if err != nil {
		return err
	}
	byCase, err := withStrictDecisionJournal(ctx, s, func(db *DB, journal bool) (map[string]targetWriteSpec, error) {
		query := chronicRangeTargetsSQL + dbtmetrics.ChipTargetsSQL("selected") + `)`
		if journal {
			query += `, decision_packets as (
          select 'chip_targets'::text as metric,concat_ws('/',i.target_date,i.sub_score,i.target_kind) as decision_key,
                 1 as formula_version,to_jsonb(i)-'case_id' as inputs,to_jsonb(o)-'case_id' as result
          from selected i join outcomes o using(case_id,sub_score,target_kind)
        )` + decisionJournalInsertSQL
		}
		rows, err := db.pool.Query(ctx, query+` select case_id,target_value,eligible,reason from outcomes`,
			SubScoreChronicLoad, json.RawMessage(payload), cfg.MinBreachDays, cfg.MinAcuteDensity, chronicRangeKinds)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make(map[string]targetWriteSpec, len(plan)*2)
		for rows.Next() {
			var id string
			var r targetWriteSpec
			if err := rows.Scan(&id, &r.Value, &r.Eligible, &r.Reason); err != nil {
				return nil, err
			}
			out[id] = r
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if len(out) != len(plan)*len(chronicRangeKinds) {
			return nil, fmt.Errorf("returned %d of %d targets", len(out), len(plan)*len(chronicRangeKinds))
		}
		return out, nil
	})
	if err != nil {
		return err
	}
	for _, p := range plan {
		p.labels = make(map[string]targetWriteSpec, 2)
		for _, kind := range chronicRangeKinds {
			r, ok := byCase[p.date+"/"+kind]
			if !ok {
				return fmt.Errorf("missing target %s/%s", p.date, kind)
			}
			if r.Reason == "" {
				return fmt.Errorf("empty eligibility reason %s/%s", p.date, kind)
			}
			p.labels[kind] = r
		}
	}
	return nil
}

const chronicRangeBaselinesSQL = `with cases as (
	select c.case_id, c.kind, c.dt, c.epoch_start, c.days
	from jsonb_to_recordset($2::jsonb) as c(case_id text, kind text, dt text, epoch_start text, days jsonb)
), selected as (
	select case_id, $1::text as sub_score, ''::text as target_kind,
	       dt::date as as_of_date, nullif(epoch_start,'')::date as epoch_start, days from cases
), predictions as (`

func (s *DB) chronicRangeBaselines(ctx context.Context, plan []*chronicRangeDate) error {
	type bcase struct {
		CaseID     string          `json:"case_id"`
		Kind       string          `json:"kind"`
		D          string          `json:"dt"`
		EpochStart string          `json:"epoch_start"`
		Days       json.RawMessage `json:"days"`
	}
	cases := make([]bcase, 0, len(plan)*2)
	for _, p := range plan {
		for _, kind := range chronicRangeKinds {
			cases = append(cases, bcase{CaseID: p.date + "/" + kind, Kind: kind, D: p.date, EpochStart: p.epochStart, Days: p.baselineDays[kind]})
		}
	}
	payload, err := json.Marshal(cases)
	if err != nil {
		return err
	}
	byCase, err := withStrictDecisionJournal(ctx, s, func(db *DB, journal bool) (map[string]naiveBaselineRow, error) {
		query := chronicRangeBaselinesSQL + dbtmetrics.ChipBaselineSQL("selected") + `)`
		if journal {
			query += `, decision_packets as (
          select 'chip_baseline'::text as metric,concat_ws('/',i.as_of_date,i.sub_score,k.kind) as decision_key,
                 1 as formula_version,(to_jsonb(i)-'case_id')||jsonb_build_object('target_kind',k.kind) as inputs,
                 (select jsonb_agg(to_jsonb(p)-'case_id'-'target_kind' order by baseline_kind) from predictions p where p.case_id=i.case_id) as result
          from selected i join cases k using(case_id)
        )` + decisionJournalInsertSQL
		}
		rows, err := db.pool.Query(ctx, query+` select case_id,baseline_kind,predicted,reason from predictions order by case_id,baseline_kind`,
			SubScoreChronicLoad, json.RawMessage(payload))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make(map[string]naiveBaselineRow, len(cases))
		for rows.Next() {
			var id string
			var row naiveBaselineRow
			if err := rows.Scan(&id, &row.BaselineKind, &row.Value, &row.Reason); err != nil {
				return nil, err
			}
			if _, dup := out[id]; dup || row.BaselineKind != BaselineKindEventBaseRate {
				return nil, fmt.Errorf("unexpected event baselines for %s", id)
			}
			out[id] = row
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if len(out) != len(cases) {
			return nil, fmt.Errorf("returned %d of %d baselines", len(out), len(cases))
		}
		return out, nil
	})
	if err != nil {
		return err
	}
	for _, p := range plan {
		p.baselines = make(map[string]naiveBaselineRow, 2)
		for _, kind := range chronicRangeKinds {
			row := byCase[p.date+"/"+kind]
			row.TargetKind = kind
			// Same joint-state contract SaveNaiveBaseline enforces.
			if row.Value != nil && row.Reason != "" || row.Value == nil && !IsBaselineReasonValid(row.Reason) {
				return fmt.Errorf("invalid baseline reason %q for %s/%s", row.Reason, p.date, kind)
			}
			p.baselines[kind] = row
		}
	}
	return nil
}

const chronicRangeTargetUpsertSQL = `
	INSERT INTO target_snapshots
		(date, sub_score, target_kind, target_value, eligible, eligibility_reason,
		 data_coverage, source_epoch, formula_version, computed_at)
	SELECT u.d, $1::text, u.k, u.v, u.e, u.r, u.c::jsonb, u.ep, $2::int, NOW()
	  FROM unnest($3::text[], $4::text[], $5::float8[], $6::bool[], $7::text[], $8::text[], $9::text[]) AS u(d, k, v, e, r, c, ep)
	ON CONFLICT (date, sub_score, target_kind) DO UPDATE SET
		target_value = excluded.target_value,
		eligible = excluded.eligible,
		eligibility_reason = excluded.eligibility_reason,
		data_coverage = excluded.data_coverage,
		source_epoch = excluded.source_epoch,
		formula_version = excluded.formula_version,
		computed_at = NOW()`

const chronicRangeBaselineUpsertSQL = `
	INSERT INTO naive_baselines
		(date, sub_score, target_kind, baseline_kind, predicted_value,
		 reason, source_epoch, formula_version, computed_at)
	SELECT u.d, $1::text, u.k, $2::text, u.v, nullif(u.r, ''), u.ep, $3::int, NOW()
	  FROM unnest($4::text[], $5::text[], $6::float8[], $7::text[], $8::text[]) AS u(d, k, v, r, ep)
	ON CONFLICT (date, sub_score, target_kind, baseline_kind) DO UPDATE SET
		predicted_value = excluded.predicted_value,
		reason = excluded.reason,
		source_epoch = excluded.source_epoch,
		formula_version = excluded.formula_version,
		computed_at = NOW()`

func (s *DB) chronicRangeWrite(ctx context.Context, plan []*chronicRangeDate) error {
	n := len(plan) * len(chronicRangeKinds)
	var (
		tDate, tKind, tReason, tCov, tEpoch []string
		tValue                              []*float64
		tEligible                           []bool
		bDate, bKind, bReason, bEpoch       []string
		bValue                              []*float64
	)
	for _, p := range plan {
		for _, kind := range chronicRangeKinds {
			l := p.labels[kind]
			tDate, tKind = append(tDate, p.date), append(tKind, kind)
			tValue, tEligible = append(tValue, l.Value), append(tEligible, l.Eligible)
			tReason, tCov, tEpoch = append(tReason, l.Reason), append(tCov, string(p.cov)), append(tEpoch, p.epoch)
			b := p.baselines[kind]
			bDate, bKind = append(bDate, p.date), append(bKind, kind)
			bValue, bReason, bEpoch = append(bValue, b.Value), append(bReason, b.Reason), append(bEpoch, p.epoch)
		}
	}
	tag, err := s.pool.Exec(ctx, chronicRangeTargetUpsertSQL, SubScoreChronicLoad, chronicLoadFormulaVersion,
		tDate, tKind, tValue, tEligible, tReason, tCov, tEpoch)
	if err != nil {
		return fmt.Errorf("batch save chronic targets: %w", err)
	}
	if tag.RowsAffected() != int64(n) {
		return fmt.Errorf("batch save chronic targets: wrote %d of %d", tag.RowsAffected(), n)
	}
	tag, err = s.pool.Exec(ctx, chronicRangeBaselineUpsertSQL, SubScoreChronicLoad, BaselineKindEventBaseRate, chronicLoadFormulaVersion,
		bDate, bKind, bValue, bReason, bEpoch)
	if err != nil {
		return fmt.Errorf("batch save chronic baselines: %w", err)
	}
	if tag.RowsAffected() != int64(n) {
		return fmt.Errorf("batch save chronic baselines: wrote %d of %d", tag.RowsAffected(), n)
	}
	return s.chronicRangeFeatures(ctx, plan)
}

var chronicRangeFeatureSQL = `with feature_receipt as (
	select 'chip_features'::text as metric,u.d||'/'||$1::text as decision_key,
	  'current'::text as input_hash,
	  statement_timestamp() as captured_at,1 as formula_version,u.i::jsonb as inputs,u.f::jsonb as result,
	  u.d as dt, u.ep as source_epoch
	from unnest($2::text[],$3::text[],$4::text[],$5::text[]) as u(d,i,f,ep)
), replay as (` + dbtmetrics.ChipFeatureReplaySQL("feature_receipt") + `), canonical as (
	select fr.dt, fr.source_epoch, jsonb_strip_nulls(fr.result || coalesce((
	  select jsonb_object_agg(k,v) from replay r
	  cross join lateral jsonb_each(to_jsonb(r)) as fields(k,v)
	  where r.date = fr.dt and k = any(case r.sub_score
	    when 'chronic_load' then array['recovery_3d_today','recovery_3d_baseline_mean_45d','recovery_3d_baseline_sd_45d','recovery_3d_z_today','recovery_eligible_count_45d','recovery_eligible_count_180d','paired_count_to_t','warmup_met','warmup_complete_45d','warmup_complete_180d']
	    else array[]::text[] end)
	),'{}'::jsonb)) as features, fr.inputs
	from feature_receipt fr
	where exists (select from replay r where r.date = fr.dt)
)`

func (s *DB) chronicRangeFeatures(ctx context.Context, plan []*chronicRangeDate) error {
	var dates, inputs, features, epochs []string
	for _, p := range plan {
		dates, inputs = append(dates, p.date), append(inputs, string(p.replayInputs))
		features, epochs = append(features, string(p.features)), append(epochs, p.epoch)
	}
	_, err := withStrictDecisionJournal(ctx, s, func(db *DB, journal bool) (struct{}, error) {
		query := chronicRangeFeatureSQL
		if journal {
			query += `, decision_packets as (
          select 'chip_features'::text as metric,canonical.dt||'/'||$1::text as decision_key,1 as formula_version,
            canonical.inputs as inputs,canonical.features as result from canonical)` + decisionJournalInsertSQL
		}
		query += ` insert into feature_snapshots
          (date,sub_score,features,source_epoch,feature_version,computed_at)
          select dt,$1::text,canonical.features,canonical.source_epoch,$6::int,now() from canonical
          on conflict (date,sub_score) do update set
            features=excluded.features,source_epoch=excluded.source_epoch,
            feature_version=excluded.feature_version,computed_at=now()`
		tag, err := db.pool.Exec(ctx, query, SubScoreChronicLoad, dates, inputs, features, epochs, chronicLoadFeatureVersion)
		if err != nil {
			return struct{}{}, fmt.Errorf("batch save canonical feature snapshots: %w", err)
		}
		if tag.RowsAffected() != int64(len(plan)) {
			return struct{}{}, fmt.Errorf("batch save canonical feature snapshots: wrote %d of %d", tag.RowsAffected(), len(plan))
		}
		return struct{}{}, nil
	})
	return err
}
