package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/today_guidance_v1.sql
var todayGuidanceMacro string

// TodayGuidanceSQL evaluates the dashboard action caps on a caller-owned input
// relation (case_id, energy_action, readiness_status, readiness_confidence,
// illness_confidence, sleep_confidence). Localised prose stays in Go; the SQL
// returns the action, confidence, a reason code and the cap steps.
func TodayGuidanceSQL(inputs string) string {
	return strings.ReplaceAll(macroBody(todayGuidanceMacro), "{{ inputs }}", inputs)
}
