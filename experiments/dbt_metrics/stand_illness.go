//go:build stand

package dbtmetrics

import _ "embed"

//go:embed macros/stand_illness_night_v1.sql
var standIllnessNightMacro string

// StandIllnessNightSQL renders the offline confirmation policies.
func StandIllnessNightSQL(inputs string) string { return withInputs(standIllnessNightMacro, inputs) }

//go:embed macros/stand_illness_safety_v1.sql
var standIllnessSafetyMacro string

// StandIllnessSafetySQL compares paired classifications on the offline stand.
func StandIllnessSafetySQL(inputs string) string { return withInputs(standIllnessSafetyMacro, inputs) }

//go:embed macros/stand_illness_moderate_v1.sql
var standIllnessModerateMacro string

// StandIllnessModerateSQL compares additional support for a moderate restriction.
func StandIllnessModerateSQL(inputs string) string {
	return withInputs(standIllnessModerateMacro, inputs)
}
