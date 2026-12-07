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
