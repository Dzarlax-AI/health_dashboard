package storage

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

//go:embed sql/hdbt_decision_inputs.sql
var decisionJournalDDL string

const decisionPublishedReadPredicate = `exists (
    select from hdbt_state s
    where s.singleton and s.shadow_enabled
      and not exists (
        select from unnest(array['hdbt_state','hdbt_decision_results','hdbt_decision_queue']) rel
        where to_regclass(format('%I.%I',current_schema(),rel)) is distinct from to_regclass(rel)
      )
) and not exists (
    select from hdbt_decision_queue q where q.blocked_reason is not null
      and (q.metric,q.decision_key,q.input_hash)=(r.metric,r.decision_key,r.input_hash)
)`

const decisionCaptureProbeSQL = `select (current_setting('transaction_read_only')='off'
            and to_regclass(format('%I.hdbt_decision_inputs',current_schema()))=to_regclass('hdbt_decision_inputs')
            and to_regclass(format('%I.settings',current_schema()))=to_regclass('settings')) is true`

// Only a writer that can physically capture pays for JSON packaging. One
// structural probe covers every result in a bulk score query. Older or read-only handles keep the
// original solver. A failed receipt insert cannot abort a caller's transaction.
func withDecisionJournal[T any](ctx context.Context, s *DB, read func(*DB, bool) (T, error)) (T, error) {
	return withDecisionJournalMode(ctx, s, false, read)
}

// noDecisionJournalKey marks a context whose evaluations write no decision
// receipts: the grid pass, whose rows are the receipts.
type noDecisionJournalKey struct{}

func withoutDecisionJournal(ctx context.Context) context.Context {
	return context.WithValue(ctx, noDecisionJournalKey{}, true)
}

// withStrictDecisionJournal is withDecisionJournal for a statement covering
// many decisions. Unjournaled evaluation is accepted only when capture is
// confirmed off (or bypassed for a profile graph). A failed flag probe, savepoint
// or journaled attempt is returned as an error rather than silently dropping the
// receipts of every decision in the statement; the caller falls back to
// per-decision writes, which keep best-effort capture at their own granularity.
func withStrictDecisionJournal[T any](ctx context.Context, s *DB, read func(*DB, bool) (T, error)) (T, error) {
	return withDecisionJournalMode(ctx, s, true, read)
}

// errDecisionJournalSavepointFailed marks a journal SAVEPOINT that could not be
// opened, rolled back or released inside a maintenance unit. The parent
// transaction is then aborted or in an unknown state, whatever SQLSTATE the
// error wraps.
var errDecisionJournalSavepointFailed = errors.New("decision journal savepoint failed; parent transaction must be rolled back")

func withDecisionJournalMode[T any](ctx context.Context, s *DB, strict bool, read func(*DB, bool) (T, error)) (T, error) {
	if s.profileGraphSchema != "" || ctx.Value(noDecisionJournalKey{}) != nil {
		return read(s, false)
	}
	var result T
	var enabled bool
	var unit *cacheTransaction
	if u, ok := s.pool.(*cacheTransaction); ok {
		unit = u
		// After the first probe in this transaction succeeded, the referenced
		// relations are known to exist, so an unavailable writer re-checks the
		// structural probe directly on the unit without opening a savepoint.
		if unit.decisionCapture.Load() == decisionCaptureDisabled {
			if err := unit.QueryRow(ctx, decisionCaptureProbeSQL).Scan(&enabled); err != nil {
				if ctx.Err() != nil {
					return result, ctx.Err()
				}
				// A confirmed rollback or a marker is not "capture unavailable":
				// it goes to the runner before any fallback.
				if strict || propagateUnitError(ctx, err, s.inMaintenanceUnit()) {
					return result, err
				}
				return read(s, false)
			}
			if !enabled {
				return read(s, false)
			}
			unit.decisionCapture.Store(decisionCaptureEnabled)
		}
	}
	attempt := func(db *DB, known bool) error {
		if !known {
			err := db.pool.QueryRow(ctx, decisionCaptureProbeSQL).Scan(&enabled)
			if err != nil {
				return err
			}
			if unit != nil {
				state := decisionCaptureDisabled
				if enabled {
					state = decisionCaptureEnabled
				}
				unit.decisionCapture.Store(state)
			}
		} else {
			enabled = true
		}
		if !enabled {
			return nil
		}
		var err error
		result, err = read(db, true)
		return err
	}
	var err error
	if unit != nil {
		known := unit.decisionCapture.Load() == decisionCaptureEnabled
		err = func() error {
			save, beginErr := unit.Begin(ctx)
			if beginErr != nil {
				return fmt.Errorf("%w: begin: %w", errDecisionJournalSavepointFailed, beginErr)
			}
			settled := false
			defer func() {
				if !settled { // a panic in the attempt
					_ = rollbackWithCleanupTimeout(ctx, save)
				}
			}()
			workErr := attempt(&DB{pool: &cacheTransaction{Tx: save, ctx: ctx}}, known)
			settled = true
			if workErr != nil {
				// The work error stays as it is once the savepoint is rolled back.
				if rbErr := rollbackWithCleanupTimeout(ctx, save); rbErr != nil {
					return fmt.Errorf("%w: rollback failed: %w (after: %w)", errDecisionJournalSavepointFailed, rbErr, workErr)
				}
				return workErr
			}
			if commitErr := save.Commit(ctx); commitErr != nil {
				return fmt.Errorf("%w: release: %w", errDecisionJournalSavepointFailed, commitErr)
			}
			return nil
		}()
	} else {
		err = attempt(s, false)
	}
	// A failed savepoint leaves the unit's transaction aborted or unknown;
	// neither the ordinary calculation nor a per-decision fallback may run on it.
	if err != nil && maintenanceFatalMarker(err) {
		return result, err
	}
	if err == nil && enabled {
		return result, nil
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	// Inside a unit a confirmed rollback (40001/40P01) of the capture attempt must
	// not turn into an uncaptured calculation that commits without its receipt:
	// the runner retries the unit instead.
	if unit != nil && err != nil && propagateUnitError(ctx, err, s.inMaintenanceUnit()) {
		return result, err
	}
	if strict && err != nil {
		return result, err
	}
	if err != nil && enabled {
		log.Print("dbt decision capture failed; using ordinary calculation")
	}
	return read(s, false)
}

// A bulk evaluation publishes all its receipts with the result SELECT in the
// same database statement. Retries keep the first observed receipt. Formula
// revision contributes to the ID even when a revision leaves values equal.
const decisionJournalInsertSQL = `, saved_inputs as (
    insert into hdbt_decision_inputs(metric,decision_key,input_hash,captured_at,formula_version,inputs,result)
    select metric,decision_key,encode(sha256(convert_to(jsonb_build_array(formula_version,inputs)::text,'UTF8')),'hex'),
        statement_timestamp(),formula_version,inputs,result from decision_packets
    on conflict(metric,decision_key,input_hash) do nothing
)`

// DecisionJournalParity reports only counts, including receipts for which a
// future or retired formula version has no compatible replay in this graph.
type DecisionJournalParity struct {
	Recorded    int `json:"recorded"`
	Matched     int `json:"matched"`
	Missing     int `json:"missing"`
	Different   int `json:"different"`
	Unsupported int `json:"unsupported"`
}

// CompareLocalDecisionJournal verifies one dated decision, including each
// revision observed on that date. Schema and role come from the local handle.
func (s *DB) CompareLocalDecisionJournal(ctx context.Context, metric, date string) (DecisionJournalParity, error) {
	var summary DecisionJournalParity
	if s.profileGraphSchema == "" {
		return summary, errors.New("journal replay requires an isolated local graph")
	}
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return summary, err
	}
	var kind, key, model, id, projection string
	// The receipt result compared with the model projection. Formula 4 adds the status, the present
	// weight and the components to the readiness result; the replay model exposes the four score keys.
	resultExpr := "j.result"
	var version int
	switch metric {
	case "today":
		kind, key, model, id, version = "today_decision", date, "daily_decision_boundary_v1", "capture", 1
		projection = `jsonb_build_object('mode',m.decision_mode,'evidence_domains',m.evidence_domains,'signal_keys',m.signal_keys)`
	case "energy":
		kind, key, model, id, version = "energy_bank", date, "semantic_energy_bank_v3", "capture_id", DefaultEnergyConfig().FormulaVersion
		projection = `jsonb_build_object('Bank',m.signed_bank,'Display',m.display_bank,'State',m.state,'Flags',m.flags,
            'FormulaVersion',m.formula_version,'AlphaUsed',m.alpha_used,'TodayDrain',m.drain_delta,'TodayRestore',m.restore_delta,'Components',m.components)`
	case "readiness-history", "readiness-morning":
		kind, key, model, id, version = "readiness", strings.TrimPrefix(metric, "readiness-")+"/"+date, "semantic_readiness_score_v1", "case_id", ScoreVersion
		resultExpr = "(j.result-'Status'-'PresentWeight'-'Components')"
		projection = `jsonb_build_object('RawScore',m.raw_score,'DisplayScore',m.solver_display_score,
            'Confidence',coalesce(m.solver_confidence,''),'CapReason',coalesce(m.solver_cap_reason,''))`
	default:
		return summary, errors.New("unsupported decision metric")
	}
	receiptID := "'journal:'||j.input_hash"
	if metric == "today" {
		receiptID = "to_jsonb(" + receiptID + ")"
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := s.pool.QueryRow(ctx, `select count(*),count(*) filter(where supported and found and same),
        count(*) filter(where supported and not found),count(*) filter(where supported and found and not same),
        count(*) filter(where not supported) from (
        select j.formula_version=$3 as supported,m.`+id+` is not null as found,`+resultExpr+`=`+projection+` as same
        from hdbt_decision_inputs j left join `+s.profileGraphRelation(model)+` m
          on m.profile=current_user and m.`+id+`=`+receiptID+`
        where j.metric=$1 and j.decision_key=$2) records`, kind, key, version).Scan(&summary.Recorded, &summary.Matched, &summary.Missing, &summary.Different, &summary.Unsupported)
	return summary, err
}
