package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/insight_energy_hour_v1.sql
var insightEnergyHour string

// InsightEnergyHourSQL accepts a code-owned tenant relation only.
func InsightEnergyHourSQL(relation string) string {
	return strings.NewReplacer("{{ snapshots }}", relation, "{{ cutoff }}", "$1::timestamptz", "{{ zone }}", "$2::text", "{{ current_bank }}", "$3::int").Replace(macroBody(insightEnergyHour))
}

//go:embed macros/insight_energy_hour_v2.sql
var insightEnergyHourV2 string

// InsightEnergyHourV2SQL compares the live bank ($3) with the same local hour
// of the unified grid (code-owned relation) over the 28 preceding days.
func InsightEnergyHourV2SQL(grid string) string {
	return strings.NewReplacer("{{ grid }}", grid, "{{ cutoff }}", "$1::timestamptz", "{{ zone }}", "$2::text", "{{ current_bank }}", "$3::int").Replace(macroBody(insightEnergyHourV2))
}
