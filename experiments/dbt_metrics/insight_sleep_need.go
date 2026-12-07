package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/insight_sleep_need_v1.sql
var insightSleepNeedMacro string

//go:embed macros/insight_typical_wake_v1.sql
var insightTypicalWakeMacro string

// InsightSleepNeedSQL is the sleep need of insight_day/2 receipts. receipts is
// a relation with input_hash, inputs (jsonb) and d (date). One row per receipt:
// need_h, basis (goal|usual|none), n, window_from, window_to.
func InsightSleepNeedSQL(receipts string) string {
	return strings.ReplaceAll(macroBody(insightSleepNeedMacro), "{{ receipts }}", receipts)
}

// InsightTypicalWakeSQL is the typical wake time of insight_day/2 receipts, on
// the same relation. One row per receipt: wake_min (null below seven values), n.
func InsightTypicalWakeSQL(receipts string) string {
	return strings.ReplaceAll(macroBody(insightTypicalWakeMacro), "{{ receipts }}", receipts)
}
