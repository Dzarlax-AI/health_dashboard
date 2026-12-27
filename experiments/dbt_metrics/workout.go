package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/workout_period_totals.sql
var workoutPeriodMacro string

//go:embed macros/workout_type_totals.sql
var workoutTypeMacro string

// Substitute code-owned relations and predicates. Caller values use pgx bind parameters.
func workoutSQL(macro string, replacements ...string) string {
	return strings.NewReplacer(replacements...).Replace(macroBody(macro))
}

func WorkoutPeriodSQL(filterByName bool) string {
	scope := "s.start_time between $1 and $2"
	if filterByName {
		scope += " and s.name=$3"
	}
	return workoutSQL(workoutPeriodMacro, "{{ sessions }}", "workouts", "{{ scope }}", scope)
}

// CapturedWorkoutPeriodSQL evaluates the same totals on the selected receipt rows.
func CapturedWorkoutPeriodSQL() string {
	return workoutSQL(workoutPeriodMacro, "{{ sessions }}", "sessions", "{{ scope }}", "true")
}

func WorkoutTypeSQL() string {
	return workoutSQL(workoutTypeMacro, "{{ sessions }}", "workouts", "{{ scope }}", "true")
}

//go:embed macros/workout_zone_seconds.sql
var workoutZoneMacro string

func WorkoutZoneSecondsSQL() string {
	return workoutSQL(workoutZoneMacro, "{{ input }}", "$1::jsonb")
}

//go:embed macros/workout_day_context_v1.sql
var workoutContextMacro string

//go:embed macros/workout_valid_v1.sql
var workoutValidMacro string

//go:embed macros/workout_usual_v1.sql
var workoutUsualMacro string

// WorkoutValidSQL renders the finished sessions (workout_valid_v1) of a trusted
// relation up to the cutoff expression.
func WorkoutValidSQL(relation, cutoff string) string {
	return workoutSQL(workoutValidMacro, "{{ sessions }}", relation, "{{ cutoff }}", cutoff)
}

// WorkoutUsualSQL renders the usual workout (workout_usual_v1) of the targets:
// external_id, samples, minutes, pulse, kcal, km.
func WorkoutUsualSQL(valid, targets string) string {
	return workoutSQL(workoutUsualMacro, "{{ valid }}", valid, "{{ targets }}", targets)
}

// WorkoutContextSQL accepts only the storage layer's trusted tenant relation.
func WorkoutContextSQL(relation string) string {
	context := strings.NewReplacer(
		"{{ workout_valid_v1(sessions, cutoff) }}", WorkoutValidSQL(relation, "$2::timestamptz"),
		"{{ workout_usual_v1('valid', 'latest') }}", WorkoutUsualSQL("valid", "latest"),
	).Replace(workoutContextMacro)
	return workoutSQL(context, "{{ today }}", "$1::date", "{{ cutoff }}", "$2::timestamptz", "{{ zone }}", "$3::text", "{{ days }}", "$4::int", "{{ row_limit }}", "$5::int")
}

//go:embed macros/workout_pulse_v1.sql
var workoutPulseMacro string

// WorkoutPulseSQL renders the watch's average pulse (id, pulse, source) of
// sessions (id, start_time, end_time) from points (id, instant, qty, source).
func WorkoutPulseSQL(sessions, points string) string {
	return strings.NewReplacer("{{ sessions }}", sessions, "{{ points }}", points).
		Replace(macroBody(stripJinjaComments(workoutPulseMacro)))
}

//go:embed macros/workout_pulse_shape_v1.sql
var workoutPulseShapeMacro string

// WorkoutPulseShapeSQL renders how the pulse went through sessions (id,
// start_time, end_time) from points (id, instant, qty, source):
// id, calm_start, peak_at, fell.
func WorkoutPulseShapeSQL(sessions, points string) string {
	return strings.NewReplacer("{{ sessions }}", sessions, "{{ points }}", points).
		Replace(macroBody(stripJinjaComments(workoutPulseShapeMacro)))
}
