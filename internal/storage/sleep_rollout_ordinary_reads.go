package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The return to ordinary reads is the fenced rollback of the revision-bound
// path. The reader consults a publication's projection before the process flag
// and the prepared setting (readSleepRolloutSnapshotTraced), and the
// revision-bound rollback keeps that projection on the inactive publication.
// So after a rollback the projection still answers until both the publication's
// projection and the prepared sleep_go_projection setting are gone. This
// transition removes both in one transaction under the rollout lock. Afterwards
// every reader answers from the ordinary Go inputs, as after a legacy rollback.

// ErrSleepOrdinaryReadsNotCaughtUp refuses the cutover while accepted uploads
// are still pending or cached dates are dirty. Retry once ingest settles.
var ErrSleepOrdinaryReadsNotCaughtUp = errors.New("ordinary sleep inputs have not caught up to the transition boundary")

// RolloutOrdinaryReadsKind is the RolloutTransition.Kind of this transition.
const RolloutOrdinaryReadsKind = "ordinary_reads"

// Change names of a return to ordinary reads.
const (
	OrdinaryReadsClearPublicationProjection = "clear_publication_projection"
	OrdinaryReadsDeletePreparedProjection   = "delete_prepared_projection"
)

// RolloutOrdinaryReads is the reviewed plan of a return to ordinary reads and,
// after the transition, its result. Evidence fingerprints exactly the reader
// state the plan describes; the transition refuses any other state.
type RolloutOrdinaryReads struct {
	Node   RolloutNode `json:"node"`
	Tenant uuid.UUID   `json:"tenant"`
	Mode   RolloutMode `json:"mode"`
	// Publication is the stored publication before the transition.
	Publication *RolloutPublication `json:"publication,omitempty"`
	// PreparedProjection is the stored sleep_go_projection setting, verbatim.
	PreparedProjection *string `json:"prepared_projection,omitempty"`
	// ProcessProjectionFlag reports HEALTH_SLEEP_GO_PROJECTION_ENABLED (with
	// v2) in the process that made the plan; it does not enter the evidence.
	ProcessProjectionFlag bool     `json:"process_projection_flag"`
	Changes               []string `json:"changes"`
	Evidence              string   `json:"evidence"`
	Applied               bool     `json:"applied"`
}

type rolloutOrdinaryReader interface {
	planOrdinaryReads(ctx context.Context, db *DB, tenant uuid.UUID) (RolloutOrdinaryReads, error)
	returnToOrdinaryReads(ctx context.Context, db *DB, tenant uuid.UUID, evidence string) (RolloutOrdinaryReads, error)
}

func ordinaryReader(node RolloutNode) (rolloutOrdinaryReader, error) {
	producer, err := rolloutProducer(node)
	if err != nil {
		return nil, err
	}
	reader, ok := producer.(rolloutOrdinaryReader)
	if !ok {
		return nil, fmt.Errorf("rollout node %q has no return to ordinary reads", node)
	}
	return reader, nil
}

// PlanRolloutOrdinaryReads reads, without writing, what a return to ordinary
// reads would change and the evidence the operator passes to the transition.
func (s *DB) PlanRolloutOrdinaryReads(ctx context.Context, node RolloutNode, tenant uuid.UUID) (RolloutOrdinaryReads, error) {
	reader, err := ordinaryReader(node)
	if err != nil {
		return RolloutOrdinaryReads{}, err
	}
	return reader.planOrdinaryReads(ctx, s, tenant)
}

// ReturnRolloutToOrdinaryReads applies a reviewed plan. A plan without changes
// is a no-op and records nothing.
func (s *DB) ReturnRolloutToOrdinaryReads(ctx context.Context, node RolloutNode, tenant uuid.UUID, evidence string) (RolloutOrdinaryReads, error) {
	reader, err := ordinaryReader(node)
	if err != nil {
		return RolloutOrdinaryReads{}, err
	}
	return reader.returnToOrdinaryReads(ctx, s, tenant, evidence)
}

func (sleepRolloutProducer) planOrdinaryReads(ctx context.Context, db *DB, tenant uuid.UUID) (RolloutOrdinaryReads, error) {
	if !db.sleepRolloutTenant || tenant == uuid.Nil {
		return RolloutOrdinaryReads{}, errors.New("sleep ordinary reads require a restricted tenant")
	}
	tx, err := db.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return RolloutOrdinaryReads{}, err
	}
	defer tx.Rollback(context.Background())
	plan, _, err := sleepOrdinaryReadsState(ctx, tx, tenant)
	if err != nil {
		return plan, err
	}
	return plan, tx.Commit(ctx)
}

func (sleepRolloutProducer) returnToOrdinaryReads(ctx context.Context, db *DB, tenant uuid.UUID, evidence string) (RolloutOrdinaryReads, error) {
	if !db.sleepRolloutTenant || tenant == uuid.Nil || evidence == "" {
		return RolloutOrdinaryReads{}, errors.New("sleep ordinary reads require a restricted tenant and reviewed evidence")
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return RolloutOrdinaryReads{}, err
	}
	defer tx.Rollback(context.Background())
	if err := verifySleepRolloutTenant(ctx, tx, tenant); err != nil {
		return RolloutOrdinaryReads{}, err
	}
	// Candidate writers, energy observations and switches share this lock;
	// the settings lock fences every other settings edit with the change.
	if err := lockSleepRollout(ctx, tx); err != nil {
		return RolloutOrdinaryReads{}, err
	}
	// settings carries the dirty-date journal; health_records the accepted
	// uploads. Same order as the legacy switch's input-table fence.
	if _, err := tx.Exec(ctx, `LOCK TABLE settings, health_records IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return RolloutOrdinaryReads{}, err
	}
	plan, publication, err := sleepOrdinaryReadsState(ctx, tx, tenant)
	if err != nil {
		return plan, err
	}
	if plan.Evidence != evidence {
		return plan, ErrSleepRolloutEvidenceChanged
	}
	if len(plan.Changes) == 0 {
		return plan, nil
	}
	// The ordinary readers take over at this boundary, so their inputs must
	// have caught up with every upload accepted before it, as the legacy
	// switch requires in both directions.
	var pending int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM health_records WHERE processing_status='pending'`).Scan(&pending); err != nil {
		return plan, err
	}
	if pending != 0 {
		return plan, ErrSleepOrdinaryReadsNotCaughtUp
	}
	dirty, err := pendingSleepRolloutLegacyDates(ctx, tx)
	if err != nil {
		return plan, err
	}
	if dirty != 0 {
		return plan, ErrSleepOrdinaryReadsNotCaughtUp
	}
	if publication != nil && publication.Projection != nil {
		cleared := *publication
		cleared.Projection = nil
		raw, err := json.Marshal(cleared)
		if err != nil {
			return plan, err
		}
		if _, err := tx.Exec(ctx, `UPDATE settings SET value=$2,updated_at=NOW()::text WHERE key=$1`,
			sleepRolloutPublicationSetting, string(raw)); err != nil {
			return plan, err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM settings WHERE key=$1`, SleepGoProjectionSetting); err != nil {
		return plan, err
	}
	transition := RolloutTransition{Node: RolloutNodeSleep, Tenant: tenant, From: plan.Mode, To: plan.Mode,
		Kind: RolloutOrdinaryReadsKind, Evidence: evidence, At: time.Now().UTC()}
	if publication != nil {
		after := *publication
		after.Projection = nil
		if transition.Publication, err = rolloutPublicationFromSleep(after); err != nil {
			return plan, err
		}
		transition.WindowFrom, transition.WindowThrough = publication.From, publication.Through
	}
	if err := recordRolloutTransition(ctx, tx, transition); err != nil {
		return plan, err
	}
	if err := tx.Commit(ctx); err != nil {
		return plan, err
	}
	plan.Applied = true
	log.Printf("rollout transition node=%s tenant=%s kind=%s mode=%s changes=%v evidence=%s",
		transition.Node, transition.Tenant, transition.Kind, transition.From, plan.Changes, evidence)
	return plan, nil
}

// sleepOrdinaryReadsState reads the reader state of the tenant: the mode, the
// stored publication and the prepared projection setting. Serve must be rolled
// back first; the ordinary path is not a substitute for the audited rollback.
func sleepOrdinaryReadsState(ctx context.Context, tx pgx.Tx, tenant uuid.UUID) (RolloutOrdinaryReads, *SleepRolloutPublication, error) {
	plan := RolloutOrdinaryReads{Node: RolloutNodeSleep, Tenant: tenant, Mode: RolloutModeOff,
		ProcessProjectionFlag: sleepGoProjectionProcessEnabled(), Changes: []string{}}
	if err := verifySleepRolloutTenant(ctx, tx, tenant); err != nil {
		return plan, nil, err
	}
	mode, err := optionalSetting(ctx, tx, SleepRolloutModeSetting)
	if err != nil {
		return plan, nil, err
	}
	if mode != nil {
		plan.Mode = RolloutMode(*mode)
	}
	if plan.Mode == RolloutModeServe {
		return plan, nil, errors.New("sleep rollout is in serve: roll it back with the audited switch (-mode off) first")
	}
	rawPublication, err := optionalSetting(ctx, tx, sleepRolloutPublicationSetting)
	if err != nil {
		return plan, nil, err
	}
	publication, err := readSleepRolloutPublication(ctx, tx)
	if err != nil {
		return plan, nil, err
	}
	if publication != nil {
		if publication.Tenant != tenant {
			return plan, nil, errors.New("stored sleep publication belongs to another tenant")
		}
		converted, err := rolloutPublicationFromSleep(*publication)
		if err != nil {
			return plan, nil, err
		}
		plan.Publication = &converted
		if publication.Projection != nil {
			plan.Changes = append(plan.Changes, OrdinaryReadsClearPublicationProjection)
		}
	}
	if plan.PreparedProjection, err = optionalSetting(ctx, tx, SleepGoProjectionSetting); err != nil {
		return plan, nil, err
	}
	if plan.PreparedProjection != nil {
		plan.Changes = append(plan.Changes, OrdinaryReadsDeletePreparedProjection)
	}
	digest := sha256.New()
	fmt.Fprintf(digest, "sleep-ordinary-reads-v1\n%s\n%s\n%s\n", tenant, SchemaContractChecksum(), plan.Mode)
	for _, value := range []*string{rawPublication, plan.PreparedProjection} {
		if value == nil {
			fmt.Fprintln(digest, "<absent>")
		} else {
			fmt.Fprintf(digest, "%d:%s\n", len(*value), *value)
		}
	}
	plan.Evidence = fmt.Sprintf("%x", digest.Sum(nil))
	return plan, publication, nil
}

func optionalSetting(ctx context.Context, tx pgx.Tx, key string) (*string, error) {
	var value string
	err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, key).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &value, nil
}
