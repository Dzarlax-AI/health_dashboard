package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/headline_v1.sql
var headlineMacro string

// HeadlineSQL evaluates the daily headline from calendar-aligned rhr, hrv and
// sleep float8[] series (newest first, NULL = no data) plus the awake value.
func HeadlineSQL(inputs string) string {
	return strings.ReplaceAll(macroBody(headlineMacro), "{{ inputs }}", inputs)
}
