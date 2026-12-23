package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/oxygen_cluster_rows.sql
var oxygenClusterMacro string

// OxygenClusterRowsSQL consumes the caller's date-scoped oxygen_samples CTE.
var OxygenClusterRowsSQL = macroBody(oxygenClusterMacro)

//go:embed macros/oxygen_day_v1.sql
var oxygenDayMacro string

// OxygenDaySQL consumes the caller's oxygen_samples, day_start and sleep_spans CTEs.
var OxygenDaySQL = macroBody(oxygenDayMacro)

//go:embed macros/oxygen_low_level_v1.sql
var oxygenLowLevelMacro string

// OxygenLowLevelSQL judges the low readings of day (a SQL text expression) against
// the usual ones: strong, mild or empty. It consumes the caller's oxygen_samples CTE
// of that date and the 30 dates before it.
func OxygenLowLevelSQL(day string) string {
	return strings.ReplaceAll(macroBody(oxygenLowLevelMacro), "{{ day }}", day)
}

//go:embed macros/oxygen_drop_v1.sql
var oxygenDropMacro string

// OxygenDropSQL lists the oxygen drops in the caller's oxygen_samples CTE.
var OxygenDropSQL = macroBody(oxygenDropMacro)
