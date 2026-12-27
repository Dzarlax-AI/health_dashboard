package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/headline_v1.sql
var headlineMacro string

//go:embed macros/headline_v2.sql
var headlineV2Macro string

//go:embed macros/headline_v3.sql
var headlineV3Macro string

//go:embed macros/headline_usual_v1.sql
var headlineUsualMacro string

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

// HeadlineV3SQL evaluates the headline of readiness formula 7 (headline_v2 with baseline freshness and the
// night heart-rate spread floor). Columns as HeadlineV2SQL.
func HeadlineV3SQL(inputs string) string {
	return strings.ReplaceAll(macroBody(headlineV3Macro), "{{ inputs }}", inputs)
}

// HeadlineUsualSQL tells a verdict (one row key, severity, metrics, deviation, steps) against the one usual
// value of each metric (rows metric, value), headline_usual_v1.
func HeadlineUsualSQL(headline, usual string) string {
	return strings.NewReplacer("{{ headline }}", headline, "{{ usual }}", usual).Replace(macroBody(headlineUsualMacro))
}
