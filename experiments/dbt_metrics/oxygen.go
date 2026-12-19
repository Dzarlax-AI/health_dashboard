package dbtmetrics

import _ "embed"

//go:embed macros/oxygen_cluster_rows.sql
var oxygenClusterMacro string

// OxygenClusterRowsSQL consumes the caller's date-scoped oxygen_samples CTE.
var OxygenClusterRowsSQL = macroBody(oxygenClusterMacro)

//go:embed macros/oxygen_day_v1.sql
var oxygenDayMacro string

// OxygenDaySQL consumes the caller's oxygen_samples, day_start and sleep_spans CTEs.
var OxygenDaySQL = macroBody(oxygenDayMacro)
