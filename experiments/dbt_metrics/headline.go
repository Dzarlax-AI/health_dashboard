package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/headline_v1.sql
var headlineMacro string

//go:embed macros/headline_v2.sql
var headlineV2Macro string

// HeadlineSQL evaluates the daily headline from calendar-aligned rhr, hrv and
// sleep float8[] series (newest first, NULL = no data) plus the awake value.
func HeadlineSQL(inputs string) string {
	return strings.ReplaceAll(macroBody(headlineMacro), "{{ inputs }}", inputs)
}

// HeadlineV2SQL evaluates the headline of readiness formula 5 from night series. inputs has the columns
// profile, capture, target_date, night_hr, night_hrv (jsonb night arrays), sleep float8[] and awake float8;
// the output columns are those of HeadlineSQL.
func HeadlineV2SQL(inputs string) string {
	return strings.ReplaceAll(macroBody(headlineV2Macro), "{{ inputs }}", inputs)
}
