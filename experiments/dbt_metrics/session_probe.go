//go:build insightpilot

package dbtmetrics

import _ "embed"

//go:embed macros/pilot_session_comparisons.sql
var sessionProbeMacro string

func PilotSessionSQL(relation string) string {
	return workoutSQL(sessionProbeMacro, "{{ sessions }}", relation, "{{ today }}", "$1::date", "{{ cutoff }}", "$2::timestamptz", "{{ zone }}", "$3::text", "{{ session_key }}", "$4::text", "{{ recovery_scores }}", "$5::jsonb")
}
