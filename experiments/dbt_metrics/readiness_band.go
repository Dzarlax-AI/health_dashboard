package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/readiness_band_v1.sql
var readinessBandMacro string

// ReadinessBandSQL returns the optimal/fair/low CASE expression for a score
// column. It is the only definition of the readiness band thresholds in SQL.
func ReadinessBandSQL(score string) string {
	return strings.ReplaceAll(macroBody(readinessBandMacro), "{{ score }}", score)
}
