package dbtmetrics

import (
	_ "embed"
	"regexp"
	"strings"
)

//go:embed macros/insight_json_float.sql
var insightJSONFloatMacro string

var (
	jsonFloatCall    = regexp.MustCompile(`\{\{ insight_json_float\("(.+?)"\) \}\}`)
	jsonFloatComment = regexp.MustCompile(`(?s)\{#-.*?-#\}`)
)

// expandJSONFloat inlines the insight_json_float macro calls of an embedded
// macro, with the same text dbt expands (the guarded JSON number as float8).
func expandJSONFloat(sql string) string {
	_, rest, _ := strings.Cut(insightJSONFloatMacro, "-%}")
	rest, _, _ = strings.Cut(rest, "{%- endmacro %}")
	body := strings.TrimSpace(jsonFloatComment.ReplaceAllString(rest, ""))
	return jsonFloatCall.ReplaceAllStringFunc(sql, func(call string) string {
		expr := jsonFloatCall.FindStringSubmatch(call)[1]
		return strings.ReplaceAll(body, "{{ expr }}", expr)
	})
}

//go:embed macros/insight_sleep_need_v1.sql
var insightSleepNeedMacro string

//go:embed macros/insight_typical_wake_v1.sql
var insightTypicalWakeMacro string

//go:embed macros/insight_presentation_v1.sql
var insightPresentationMacro string

// InsightPresentationSQL is the verdict presentation block of insight_day/3
// results on a relation of receipts with input_hash, inputs, d, policy (the
// insight_policy block), mode, action_id, wake_n, need_n and evening_bedtime.
// One row per receipt: presentation (jsonb).
func InsightPresentationSQL(receipts string) string {
	return expandJSONFloat(strings.ReplaceAll(macroBody(insightPresentationMacro), "{{ receipts }}", receipts))
}

// InsightSleepNeedSQL is the sleep need of insight_day/2 receipts. receipts is
// a relation with input_hash, inputs (jsonb) and d (date). One row per receipt:
// need_h, basis (goal|usual|none), n, window_from, window_to.
func InsightSleepNeedSQL(receipts string) string {
	return expandJSONFloat(strings.ReplaceAll(macroBody(insightSleepNeedMacro), "{{ receipts }}", receipts))
}

// InsightTypicalWakeSQL is the typical wake time of insight_day/2 receipts, on
// the same relation. One row per receipt: wake_min (null below seven values), n.
func InsightTypicalWakeSQL(receipts string) string {
	return expandJSONFloat(strings.ReplaceAll(macroBody(insightTypicalWakeMacro), "{{ receipts }}", receipts))
}
