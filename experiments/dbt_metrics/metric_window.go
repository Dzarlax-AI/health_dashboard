package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/metric_window.sql
var metricWindowMacro string

func metricWindowSQL(samples string) string {
	return strings.ReplaceAll(macroBody(metricWindowMacro), "{{ samples }}", samples)
}

var MetricWindowSQL = metricWindowSQL(`select $1::date - d::date as age, v
 from unnest($2::text[], $3::float8[]) as points(d,v)
 where d::date between $1::date - 28 and $1::date - 1`)

//go:embed macros/metric_insight.sql
var metricInsightMacro string

var MetricInsightSQL = strings.NewReplacer(
	"{{ inputs }}", `select $1::date as as_of, $2::text as mode, $3::float8 as threshold`,
	"{{ points }}", `select d::date as d, v from unnest($4::text[], $5::float8[]) as p(d,v)`,
	"{{ metric_window('select age,v from aligned where age>0') }}", metricWindowSQL("select age,v from aligned where age>0"),
).Replace(macroBody(metricInsightMacro))

//go:embed macros/metric_day_context.sql
var metricDayContextMacro string
var MetricDayContextSQL = macroBody(metricDayContextMacro)
