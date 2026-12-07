package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/data_freshness_v1.sql
var dataFreshnessMacro string

//go:embed macros/weekly_data_quality_v1.sql
var weeklyDataQualityMacro string

// DataFreshnessSQL is the silence of the data sources behind the report
// banners. Bind $1 is the moment of the check (timestamptz). One row per group
// (phone, sleep, watch): known, last_seen_epoch (Unix seconds, independent of the session DateStyle), age_hours (whole hours since the
// last write, never negative; NULL when unknown), silence_hours (the group's
// threshold: sleep 36, watch 36, phone 24) and stale (unknown, or older than
// the threshold by more than the exact threshold).
func DataFreshnessSQL() string {
	return strings.ReplaceAll(macroBody(dataFreshnessMacro), "{{ now }}", "$1::timestamptz")
}

// WeeklyDataQualitySQL is the numbers of the weekly digest. Bind $1 is the
// moment (timestamptz), $2 the local date today (text, YYYY-MM-DD) and $3 the
// window in days. Rows (kind, key, n) ordered by kind, key: impossible and
// suspect (key = metric, n = flagged points in the window), missed_night
// (key = day without sleep, n NULL) and watch_off_hours (n, absent without
// any HRV write).
func WeeklyDataQualitySQL() string {
	return strings.NewReplacer("{{ now }}", "$1::timestamptz", "{{ today }}", "$2::text", "{{ days }}", "$3::int").
		Replace(macroBody(weeklyDataQualityMacro))
}
