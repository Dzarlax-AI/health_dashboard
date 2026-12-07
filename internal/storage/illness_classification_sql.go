package storage

import (
	"context"
	"encoding/json"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// illnessEvaluationSQL runs illness_*_v1 on one evidence document.
var illnessEvaluationSQL = dbtmetrics.IllnessEvaluationSQL()

func (s *DB) classifyIllness(ctx context.Context, in health.IllnessEvidenceInput) (*health.IllnessSuspicion, error) {
	out, _, err := s.classifyIllnessSignals(ctx, in)
	return out, err
}

// classifyIllnessSignals also returns the signals array with the categorical
// operands the classifier reads.
func (s *DB) classifyIllnessSignals(ctx context.Context, in health.IllnessEvidenceInput) (*health.IllnessSuspicion, []byte, error) {
	payload, err := json.Marshal(in.SignalsDoc())
	if err != nil {
		return nil, nil, err
	}
	var signalsJSON []byte
	var confidence, pattern string
	if err := s.pool.QueryRow(ctx, illnessEvaluationSQL, json.RawMessage(payload)).Scan(&signalsJSON, &confidence, &pattern); err != nil {
		return nil, nil, err
	}
	var signals []health.IllnessEvidenceSignal
	if err := json.Unmarshal(signalsJSON, &signals); err != nil {
		return nil, nil, err
	}
	return health.PresentIllnessSuspicion(in, signals, confidence, pattern), signalsJSON, nil
}

// IllnessSuspicionForDate builds the evidence for a local date and classifies
// it through the dbt macros (probe and tooling entry point).
func (s *DB) IllnessSuspicionForDate(date string, checkin *health.SubjectiveCheckinSummary) (*health.IllnessSuspicion, error) {
	ctx, cancel := longCtx()
	defer cancel()
	in, err := s.buildIllnessEvidenceInput(ctx, date, checkin, nil)
	if err != nil {
		return nil, err
	}
	return s.classifyIllness(ctx, in)
}
