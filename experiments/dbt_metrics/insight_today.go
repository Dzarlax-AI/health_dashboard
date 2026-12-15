package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/insight_today_v1.sql
var insightToday string

// Relations are code-owned. Times are absolute until grouped by tenant-local date.
func InsightTodaySQL(snapshots, activity string) string {
	return strings.NewReplacer("{{ snapshots }}", snapshots, "{{ activity }}", activity,
		"{{ hourly_stress('hours') }}", HourlyStressSQL,
		"{{ params }}", `select $1::timestamptz as cutoff, $2::text as zone, $1::timestamptz at time zone $2::text as local_now,
 $3::int as current_bank,$4::int as morning,$5::float8 as active_today,$6::float8 as nap_hours,$7::float8 as threshold`,
		"{{ pulse }}", `select ts,hour_hr,coverage_ok,$11::float8 as baseline,$12::float8 as sd
 from unnest($8::timestamptz[],$9::float8[],$10::bool[]) as t(ts,hour_hr,coverage_ok)`).Replace(macroBody(insightToday))
}
