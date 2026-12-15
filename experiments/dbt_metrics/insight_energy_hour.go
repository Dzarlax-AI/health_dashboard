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
