package storage

import (
	"context"
	"encoding/json"
	"fmt"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// SleepNightAssessment is the dbt verdict for one night of /api/sleep/nights:
// the efficiency decision (recovery_sleep_assessment_v1) plus the stage
// composition (sleep_night_composition_v1).
type SleepNightAssessment struct {
	Efficiency health.SleepEfficiencyResult
	// Coverage is complete, partial or coarse; empty when the night has neither
	// a total nor any stage time.
	Coverage   string
	InBedHours *float64
	// StagePct is each stage's share of asleep time, in percent. Nil with Coverage.
	StagePct *SleepStagePct
}

// SleepStagePct is each stage's share of asleep time in percent.
type SleepStagePct struct {
	Deep, REM, Core, Unspecified float64
}

var sleepNightAssessmentSQL = `with inputs as (
    select i."Ord" as ord,i."Date"::date as day,i."Total" as total,i."Awake" as awake,
           i."Deep" as deep,i."REM" as rem,i."Core" as core,i."Unspecified" as unspecified
    from jsonb_to_recordset($1::jsonb) as i("Ord" int,"Date" text,"Total" float8,"Awake" float8,"Deep" float8,"REM" float8,"Core" float8,"Unspecified" float8)
), assessed as (` + dbtmetrics.RecoverySleepAssessmentSQL("inputs") + `), composed as (` + dbtmetrics.SleepNightCompositionSQL("inputs") + `)
select a.ord,a.eligible,a.eligibility_reason,a.efficiency,c.coverage,c.in_bed_hours,
       c.deep_pct,c.rem_pct,c.core_pct,c.unspecified_pct
from assessed a join composed c using (ord) order by a.ord`

// AssessSleepNights runs the shared dbt per-night formulas over the given
// nights and returns the verdicts keyed by the row's Date string.
func (s *DB) AssessSleepNights(ctx context.Context, rows []health.SleepRow) (map[string]SleepNightAssessment, error) {
	type input struct {
		Ord int
		health.SleepRow
	}
	inputs := make([]input, len(rows))
	for i, r := range rows {
		inputs[i] = input{Ord: i, SleepRow: r}
	}
	payload, err := json.Marshal(inputs)
	if err != nil {
		return nil, fmt.Errorf("marshal sleep night inputs: %w", err)
	}
	results, err := s.pool.Query(ctx, sleepNightAssessmentSQL, json.RawMessage(payload))
	if err != nil {
		return nil, fmt.Errorf("assess sleep nights: %w", err)
	}
	defer results.Close()
	out := make(map[string]SleepNightAssessment, len(rows))
	for results.Next() {
		var ord int
		var eligible bool
		var reason string
		var efficiency, inBed, deep, rem, core, unspecified *float64
		var coverage *string
		if err := results.Scan(&ord, &eligible, &reason, &efficiency, &coverage, &inBed, &deep, &rem, &core, &unspecified); err != nil {
			return nil, err
		}
		if ord < 0 || ord >= len(rows) {
			return nil, fmt.Errorf("sleep night assessment returned unknown row %d", ord)
		}
		a := SleepNightAssessment{
			Efficiency: health.SleepEfficiencyResult{Eligible: eligible, EligibilityReason: reason, Efficiency: efficiency},
			InBedHours: inBed,
		}
		if coverage != nil {
			a.Coverage = *coverage
		}
		if deep != nil && rem != nil && core != nil && unspecified != nil {
			a.StagePct = &SleepStagePct{Deep: *deep, REM: *rem, Core: *core, Unspecified: *unspecified}
		}
		out[rows[ord].Date] = a
	}
	if err := results.Err(); err != nil {
		return nil, err
	}
	if len(out) != len(rows) {
		return nil, fmt.Errorf("sleep night assessment returned %d of %d rows", len(out), len(rows))
	}
	return out, nil
}
