package storage

import (
	"context"
	"encoding/json"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
)

var readinessEvidenceQuery = "with inputs as (select ''::text as profile,0 as capture,$1::text as date,$2::jsonb as latest,$3::jsonb as fresh) " +
	"select evidence from (" + dbtmetrics.ReadinessEvidenceSQL("inputs") + ") e"

func evidenceFloat(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

// readinessEvidenceInputs maps the rows buildReadinessEvidence reads to the
// JSON the readiness_evidence_v1 macro takes. fresh may be nil.
func readinessEvidenceInputs(latest dailyScoreRow, fresh *dayRow) (latestJSON, freshJSON []byte, err error) {
	latestJSON, err = json.Marshal(map[string]any{
		"date": latest.date, "hrv": evidenceFloat(latest.hrv), "rhr": evidenceFloat(latest.rhr),
		"slp": evidenceFloat(latest.slp), "deep": evidenceFloat(latest.deep), "rem": evidenceFloat(latest.rem),
		"core": evidenceFloat(latest.core), "awake": evidenceFloat(latest.awake), "resp": evidenceFloat(latest.resp),
		"night_hr": evidenceFloat(latest.nightHR),
	})
	if err != nil || fresh == nil {
		return latestJSON, nil, err
	}
	freshJSON, err = json.Marshal(map[string]any{
		"hrv": evidenceFloat(fresh.hrv), "rhr": evidenceFloat(fresh.rhr), "slp": evidenceFloat(fresh.slp),
		"deep": evidenceFloat(fresh.deep), "rem": evidenceFloat(fresh.rem), "core": evidenceFloat(fresh.core),
		"awake": evidenceFloat(fresh.awake), "resp": evidenceFloat(fresh.resp),
		"hrv_n": fresh.hrvN, "rhr_n": fresh.rhrN, "resp_n": fresh.respN,
	})
	return latestJSON, freshJSON, err
}

// readinessEvidenceSQL classifies the readiness evidence of date through
// readiness_evidence_v1 from the cached latest row and today's fresh row.
func readinessEvidenceSQL(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, date string, latest dailyScoreRow, fresh *dayRow) (*health.ReadinessEvidenceInput, error) {
	latestJSON, freshJSON, err := readinessEvidenceInputs(latest, fresh)
	if err != nil {
		return nil, err
	}
	var freshArg any
	if freshJSON != nil {
		freshArg = json.RawMessage(freshJSON)
	}
	var raw []byte
	if err := q.QueryRow(ctx, readinessEvidenceQuery, date, json.RawMessage(latestJSON), freshArg).Scan(&raw); err != nil {
		return nil, err
	}
	out := &health.ReadinessEvidenceInput{}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *DB) readinessEvidenceSQL(ctx context.Context, date string, latest dailyScoreRow, fresh *dayRow) (*health.ReadinessEvidenceInput, error) {
	return readinessEvidenceSQL(ctx, s.pool, date, latest, fresh)
}

// shadowSleepEvidence classifies the sleep components of a published sleep
// block for date. The block states its own awake time, so a missing awake
// value is not read as a measured zero, except a structural zero: deep+rem+core
// add up to the total within 2% (hourly rollups drop zero awake rows).
func (s *DB) shadowSleepEvidence(ctx context.Context, date string, block *LocalShadowSleep) (*health.ReadinessEvidenceInput, error) {
	awake := health.StructuralZeroAwake(block.Total, block.Deep, block.REM, block.Core, block.Awake)
	latest, err := json.Marshal(map[string]any{
		"date": date, "slp": evidenceFloat(block.Total), "deep": evidenceFloat(block.Deep), "rem": evidenceFloat(block.REM),
		"core": evidenceFloat(block.Core), "awake": evidenceFloat(awake), "infer_zero_awake": false,
	})
	if err != nil {
		return nil, err
	}
	var raw []byte
	if err := s.pool.QueryRow(ctx, readinessEvidenceQuery, date, json.RawMessage(latest), nil).Scan(&raw); err != nil {
		return nil, err
	}
	out := &health.ReadinessEvidenceInput{}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, err
	}
	return out, nil
}
