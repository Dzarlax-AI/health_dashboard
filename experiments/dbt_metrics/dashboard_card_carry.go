package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/dashboard_card_carry_v1.sql
var dashboardCardCarryMacro string

// DashboardCardCarrySQL renders the dashboard card carry-forward (inputs expose ord, metric, today, previous, measured, previous_value).
func DashboardCardCarrySQL(inputs string) string {
	body := macroBody(stripJinjaComments(dashboardCardCarryMacro))
	return strings.ReplaceAll(body, "{{ inputs }}", inputs)
}
