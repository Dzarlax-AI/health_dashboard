package storage

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// sleepRolloutProducer delegates to the existing sleep rollout code.
type sleepRolloutProducer struct{}

func (sleepRolloutProducer) Node() RolloutNode { return RolloutNodeSleep }

func (sleepRolloutProducer) ProcessKey(db *DB) bool { return db.sleepRolloutServeEnabled() }

func (sleepRolloutProducer) Mode(ctx context.Context, q ContractCatalog) (RolloutMode, error) {
	var mode string
	err := q.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, SleepRolloutModeSetting).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return RolloutModeOff, nil
	}
	if err != nil {
		return "", err
	}
	return RolloutMode(mode), nil
}

func (sleepRolloutProducer) Publication(ctx context.Context, q ContractCatalog) (*RolloutPublication, error) {
	publication, err := readSleepRolloutPublication(ctx, q)
	if err != nil || publication == nil {
		return nil, err
	}
	converted, err := rolloutPublicationFromSleep(*publication)
	return &converted, err
}

func (sleepRolloutProducer) Audit(ctx context.Context, db *DB, tenant uuid.UUID, from, through string) (RolloutAudit, error) {
	report, err := db.AuditSleepRolloutPreparation(ctx, tenant, from, through)
	if err != nil {
		return RolloutAudit{}, err
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return RolloutAudit{}, err
	}
	audit := RolloutAudit{Node: RolloutNodeSleep, Tenant: tenant, From: report.From, Through: report.Through,
		Evidence: report.Evidence, Report: raw}
	if report.projection != nil {
		audit.Ready = report.RevisionBoundServable()
		if !report.ProjectionReady {
			audit.Reasons = append(audit.Reasons, "projection_not_ready")
		}
		if report.VerifiedProjectionDates == 0 {
			audit.Reasons = append(audit.Reasons, "no_verified_projection_dates")
		}
		return audit, nil
	}
	audit.Ready = report.LegacyPreparationComplete()
	diff := sleepOracleDiff(report.Dates)
	audit.Diff = &diff
	if report.ExpectedDates == 0 || report.MatchedDates != report.ExpectedDates {
		audit.Reasons = append(audit.Reasons, "dates_not_matched")
	}
	if report.UnownedDates != 0 {
		audit.Reasons = append(audit.Reasons, "unowned_dates")
	}
	if report.PendingMixedBatches != 0 {
		audit.Reasons = append(audit.Reasons, "pending_mixed_batches")
	}
	if report.FailedMixedBatches != 0 {
		audit.Reasons = append(audit.Reasons, "failed_mixed_batches")
	}
	if report.PendingCandidates != 0 {
		audit.Reasons = append(audit.Reasons, "pending_candidates")
	}
	return audit, nil
}

func (sleepRolloutProducer) Switch(ctx context.Context, db *DB, tenant uuid.UUID, from, through, evidence string, active bool) (RolloutPublication, error) {
	publication, err := db.switchSleepRolloutRecorded(ctx, tenant, from, through, evidence, active)
	if err != nil {
		return RolloutPublication{}, err
	}
	return rolloutPublicationFromSleep(publication)
}

func rolloutPublicationFromSleep(p SleepRolloutPublication) (RolloutPublication, error) {
	out := RolloutPublication{Node: RolloutNodeSleep, Tenant: p.Tenant, Active: p.Active,
		From: p.From, Through: p.Through, Boundary: p.Packet, Evidence: p.Evidence}
	// A prepare-time snapshot publication carries only the reader projection.
	projection := p.Projection
	if projection == nil {
		projection = p.goProjection
	}
	if projection != nil {
		raw, err := json.Marshal(projection)
		if err != nil {
			return out, err
		}
		out.Detail = raw
	}
	return out, nil
}

// switchSleepRolloutRecorded runs the sleep switch with the transition written
// in the switching transaction. The hook receives the mode read before the
// upsert; it must not re-read the mode, which would already be the new one.
func (s *DB) switchSleepRolloutRecorded(ctx context.Context, tenant uuid.UUID, from, through, evidence string, active bool) (SleepRolloutPublication, error) {
	var recorded RolloutTransition
	record := func(tx pgx.Tx, previous, mode string, p SleepRolloutPublication) error {
		published, err := rolloutPublicationFromSleep(p)
		if err != nil {
			return err
		}
		recorded = RolloutTransition{Node: RolloutNodeSleep, Tenant: tenant,
			From: RolloutMode(previous), To: RolloutMode(mode),
			WindowFrom: p.From, WindowThrough: p.Through, Evidence: p.Evidence,
			Publication: published, At: time.Now().UTC()}
		return recordRolloutTransition(ctx, tx, recorded)
	}
	publication, err := s.switchSleepRollout(ctx, tenant, from, through, evidence, active, record)
	if err != nil {
		return publication, err
	}
	s.briefingEpoch.Add(1)
	log.Printf("rollout transition node=%s tenant=%s from=%s to=%s window=%s..%s evidence=%s boundary=%d",
		recorded.Node, recorded.Tenant, recorded.From, recorded.To, recorded.WindowFrom, recorded.WindowThrough,
		recorded.Evidence, recorded.Publication.Boundary)
	return publication, nil
}
