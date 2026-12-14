package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/mcp_period_compare_v2.sql
var mcpPeriodCompareMacro string

//go:embed macros/mcp_metric_anomalies_v1.sql
var mcpMetricAnomaliesMacro string

//go:embed macros/mcp_weekly_summary_v1.sql
var mcpWeeklySummaryMacro string

//go:embed macros/mcp_personal_records_v1.sql
var mcpPersonalRecordsMacro string

// mcpPointsRelation is the input of every MCP analytics macro: one row per
// daily point with grp (period key, or empty for a single series), d (the
// YYYY-MM-DD day), q (the daily quantity) and ord (the caller's order, which
// fixes float summation order and first-occurrence tie breaks). Go passes the
// rows as a JSON array in bind parameter $1.
const mcpPointsRelation = "(select p.grp, p.d, p.q, p.ord from jsonb_to_recordset($1::jsonb) as p(grp text, d text, q float8, ord bigint))"

// mcpSQL fills the macro placeholders. Values are code-owned; caller data
// only ever travels through the $1 JSON parameter (and $2 for sigma).
func mcpSQL(macro string, replacements ...string) string {
	return strings.NewReplacer(replacements...).Replace(macroBody(macro))
}

// MCPPeriodCompareSQL returns the two-period comparison. Bind $1 is the JSON
// point rows with grp 'a' or 'b'. isSum selects the period total instead of
// the mean. The single row holds a_n, a_value, a_min, a_max, a_days,
// a_avg_per_day, the same for b, and change_pct. Value, min, max and the
// average are NULL for an empty period; change_pct is NULL when either period
// is empty or period A's value is 0.
func MCPPeriodCompareSQL(isSum bool) string {
	return mcpSQL(mcpPeriodCompareMacro, "{{ points }}", mcpPointsRelation, "{{ is_sum }}", boolLiteral(isSum))
}

// MCPMetricAnomaliesSQL returns one row per point, ordered by ord, with the
// series mean_r and stddev_r (rounded to 2 places), the point's z_r, and
// is_anomaly (|z| >= sigma on the unrounded z). Bind $1 is the JSON points and
// $2 is sigma. No rows means fewer than three points. When stddev is 0 no
// point is an anomaly.
func MCPMetricAnomaliesSQL() string {
	return mcpSQL(mcpMetricAnomaliesMacro, "{{ points }}", mcpPointsRelation, "{{ sigma }}", "$2::float8")
}

// MCPWeeklySummarySQL returns one row per ISO week (week, data_points,
// value_r), ordered by first appearance. Bind $1 is the JSON points.
func MCPWeeklySummarySQL(isSum bool) string {
	return mcpSQL(mcpWeeklySummaryMacro, "{{ points }}", mcpPointsRelation, "{{ is_sum }}", boolLiteral(isSum))
}

// MCPPersonalRecordsSQL returns the highest and lowest value of the series with
// the earliest date that reached each. Bind $1 is the JSON points. No rows
// means an empty series.
func MCPPersonalRecordsSQL() string {
	return mcpSQL(mcpPersonalRecordsMacro, "{{ points }}", mcpPointsRelation)
}

func boolLiteral(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

//go:embed macros/mcp_metric_anomalies_v2.sql
var mcpDailyAnomaliesMacro string

func MCPDailyAnomaliesSQL() string {
	return mcpSQL(mcpDailyAnomaliesMacro, "{{ points }}", mcpPointsRelation, "{{ sigma }}", "$2::float8", "{{ start_day }}", "$3")
}
