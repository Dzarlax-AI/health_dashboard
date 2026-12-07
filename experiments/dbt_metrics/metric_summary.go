package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/metric_summary_v1.sql
var metricSummaryMacro string

// MetricSummarySQL renders the per-group series summary (avg/min/max/sum/last
// and first-to-last change). inputs must expose grp, ord, date and qty.
func MetricSummarySQL(inputs string) string {
	body := macroBody(stripJinjaComments(metricSummaryMacro))
	return strings.ReplaceAll(body, "{{ inputs }}", inputs)
}
