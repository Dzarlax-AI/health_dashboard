package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/readiness_explanation_v1.sql
var readinessExplanationMacro string

// ReadinessExplanationSQL evaluates readiness_explanation_v1 on rows, a
// relation of readiness_score_v1 output columns with a src column ('today' for
// the single morning row, 'history' for the history-reader rows). It returns one
// row with the column explanation: the JSON of every explanation number.
func ReadinessExplanationSQL(rows string) string {
	return strings.ReplaceAll(macroBody(readinessExplanationMacro), "{{ rows }}", rows)
}

//go:embed macros/readiness_top_movers_v1.sql
var readinessTopMoversMacro string

//go:embed macros/readiness_baseline_state_v1.sql
var readinessBaselineStateMacro string

//go:embed macros/readiness_baseline_state_v2.sql
var readinessBaselineStateV2Macro string

// ReadinessBaselineStateV2SQL evaluates readiness_baseline_state_v2 on baselines, a relation
// with pos, key, baseline_n (int), min_n (int) and spread (float8). It returns one row with
// the column baselines: a JSON array of {key, state, n}; n counts the calendar baseline window.
func ReadinessBaselineStateV2SQL(baselines string) string {
	return strings.ReplaceAll(macroBody(readinessBaselineStateV2Macro), "{{ baselines }}", baselines)
}

// ReadinessTopMoversSQL evaluates readiness_top_movers_v1 on movers, a relation
// with name ('previous' or 'baseline'), pos, kind, key, delta_points and note. It
// returns one row with the column top_movers: the JSON of the movers to show.
func ReadinessTopMoversSQL(movers string) string {
	return strings.ReplaceAll(macroBody(readinessTopMoversMacro), "{{ movers }}", movers)
}

// ReadinessBaselineStateSQL evaluates readiness_baseline_state_v1 on baselines,
// a relation with pos, key, total (int) and spread (float8). It returns one row
// with the column baselines: a JSON array of {key, state, n}.
func ReadinessBaselineStateSQL(baselines string) string {
	return strings.ReplaceAll(macroBody(readinessBaselineStateMacro), "{{ baselines }}", baselines)
}
