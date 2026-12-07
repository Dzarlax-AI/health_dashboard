package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/readiness_evidence_v1.sql
var readinessEvidenceMacro string

// ReadinessEvidenceSQL classifies the freshness, confidence and missing reason
// of each readiness component from the dated latest row and today's fresh row.
func ReadinessEvidenceSQL(inputs string) string {
	return strings.ReplaceAll(macroBody(readinessEvidenceMacro), "{{ inputs }}", inputs)
}
