package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/trend_period_compare_v1.sql
var trendPeriodCompareMacro string

// TrendPeriodCompareSQL compares the last completed period with the previous
// equal one for every policy metric. Binds: $1 end_day (the last completed
// day), $2 days, $3 sd_factor, $4 min_share, $5 min_days; the policy arrays $6
// metric, $7 ord, $8 min_delta, $9 good, $10 adverse; the daily points $11
// metric, $12 date (YYYY-MM-DD), $13 value. One row per policy metric, in
// policy order.
var TrendPeriodCompareSQL = strings.NewReplacer(
	"{{ inputs }}", `select $1::date as end_day, $2::int as days, $3::float8 as sd_factor, $4::float8 as min_share, $5::int as min_days`,
	"{{ policy }}", `select * from unnest($6::text[], $7::int[], $8::float8[], $9::text[], $10::text[]) as p(metric, ord, min_delta, good, adverse)`,
	"{{ points }}", `select metric, d::date as d, v from unnest($11::text[], $12::text[], $13::float8[]) as p(metric, d, v)`,
).Replace(macroBody(trendPeriodCompareMacro))
