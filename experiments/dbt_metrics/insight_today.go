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

//go:embed macros/insight_today_v2.sql
var insightTodayV2 string

// InsightTodayV2SQL is InsightTodaySQL with today_load, today_stress and
// stress_coverage stated from the unified grid day (health.DaySignals), passed
// as $7..$14: sig_date, as_of_hour, load_pct, load_f4, day_stress, rest_hours,
// stress_state, stress_elevated. $1..$6 are those of v1; v2 has no pulse inputs.
func InsightTodayV2SQL(snapshots, activity string) string {
	return strings.NewReplacer("{{ snapshots }}", snapshots, "{{ activity }}", activity,
		"{{ params }}", `select $1::timestamptz as cutoff, $2::text as zone, $1::timestamptz at time zone $2::text as local_now,
 $3::int as current_bank,$4::int as morning,$5::float8 as active_today,$6::float8 as nap_hours,
 $7::text as sig_date,$8::int as as_of_hour,$9::float8 as load_pct,$10::int as load_f4,$11::float8 as day_stress,
 $12::int as rest_hours,$13::text as stress_state,coalesce($14::bool,false) as stress_elevated`).Replace(macroBody(insightTodayV2))
}
