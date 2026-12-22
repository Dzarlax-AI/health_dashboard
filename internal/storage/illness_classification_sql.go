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
	return s.queryIllness(ctx, in, illnessEvaluationSQL, in.SignalsDoc())
}

var illnessPairedSQL = dbtmetrics.IllnessPairedSQL()

func (s *DB) classifyPair(ctx context.Context, in health.IllnessEvidenceInput, joint health.IllnessSignalsDoc) (*health.IllnessSuspicion, error) {
	out, _, err := s.queryIllness(ctx, in, illnessPairedSQL, in.SignalsDoc(), joint)
	return out, err
}

type illnessClassRow struct {
	signals             []byte
	confidence, pattern string
}

func (s *DB) queryIllness(ctx context.Context, in health.IllnessEvidenceInput, query string, docs ...health.IllnessSignalsDoc) (*health.IllnessSuspicion, []byte, error) {
	args := make([]any, 0, len(docs))
	for _, doc := range docs {
		payload, err := json.Marshal(doc)
		if err != nil {
			return nil, nil, err
		}
		args = append(args, json.RawMessage(payload))
	}
	var signalsJSON []byte
	var confidence, pattern string
	// The documents hold no date: an equal pair of the same grid pass has the
	// same class.
	key := evalMemoKey("illness-class", query, docs)
	if m, ok := gridEvalMemoGet[illnessClassRow](ctx, s, key); ok {
		signalsJSON, confidence, pattern = m.signals, m.confidence, m.pattern
	} else {
		if err := s.pool.QueryRow(ctx, query, args...).Scan(&signalsJSON, &confidence, &pattern); err != nil {
			return nil, nil, err
		}
		gridEvalMemoPut(ctx, s, key, illnessClassRow{signalsJSON, confidence, pattern})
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
	return s.illnessForMorning(ctx, date, checkin, nil)
}

func (s *DB) illnessForMorning(ctx context.Context, date string, checkin *health.SubjectiveCheckinSummary, sleep *illnessSleepNight) (*health.IllnessSuspicion, error) {
	var joint health.IllnessSignalsDoc
	in, err := s.buildIllnessPair(ctx, date, checkin, sleep, &joint)
	if err != nil {
		return nil, err
	}
	return s.classifyPair(ctx, in, joint)
}
