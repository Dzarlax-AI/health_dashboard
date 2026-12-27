package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/insight_patterns_v1.sql
var patterns string

// InsightPatternsSQL accepts code-owned relations only. nights has the columns of
// completed_night_sleep.
func InsightPatternsSQL(workouts, energy, activity, nights string) string {
	return patternSQL(workouts, energy, activity, nights, "28", "28", "84")
}

// DiaryPatternsSQL keeps the longer historical comparisons offline.
func DiaryPatternsSQL(workouts, energy, activity, nights string) string {
	return patternSQL(workouts, energy, activity, nights, "30", "90", "90")
}

func patternSQL(workouts, energy, activity, nights, reference, sport, weekday string) string {
	return strings.NewReplacer("{{ reference_days }}", reference, "{{ sport_days }}", sport, "{{ weekday_days }}", weekday, "{{ today }}", "$1::text::date", "{{ scores }}", "$2::jsonb", "{{ workouts }}", workouts, "{{ zone }}", "$3::text", "{{ sleep_minutes }}", "$4::int",
		"{{ energy }}", energy, "{{ activity }}", activity, "{{ nights }}", nights, "{{ hour_start }}", "$5::timestamptz",
		"{{ cutoff }}", "$6::timestamptz", "{{ bank }}", "$7::int").Replace(macroBody(patterns))
}
