package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/activity_vs_usual_v1.sql
var activityVsUsualMacro string

// ActivityVsUsualSQL renders the percent-of-usual summary of a daily series (inputs expose date, qty).
func ActivityVsUsualSQL(inputs string) string {
	body := macroBody(stripJinjaComments(activityVsUsualMacro))
	return strings.ReplaceAll(body, "{{ inputs }}", inputs)
}
