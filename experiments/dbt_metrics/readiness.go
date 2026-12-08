package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/readiness_score_v1.sql
var readinessScoreMacro string

//go:embed macros/readiness_score_v4.sql
var readinessScoreV4Macro string

//go:embed macros/readiness_headline_v4.sql
var readinessHeadlineV4Macro string

//go:embed macros/readiness_night_vitals_v1.sql
var readinessNightVitalsMacro string

//go:embed macros/readiness_hrv_math_v1.sql
var readinessHRVMathMacro string

// ReadinessScoreV4SQL runs readiness formula 4 on the input relation supplied by
// the reader. ReadinessScoreSQL stays the formula-3 evaluator.
func ReadinessScoreV4SQL(captures string) string {
	body := macroBody(readinessScoreV4Macro)
	return strings.NewReplacer("{{ captures }}", captures, "{{ materialization }}", "materialized",
		"{{ readiness_band_v1('display_score') }}", ReadinessBandSQL("display_score")).Replace(body)
}

// ReadinessHeadlineV4SQL decides the headline key of every row of inputs
// (case_id, h_rhr, h_hrv, h_sleep, h_awake) with headline_v1.
func ReadinessHeadlineV4SQL(inputs string) string {
	body := macroBody(readinessHeadlineV4Macro)
	body = strings.ReplaceAll(body, "{{ headline_v1('h_in') }}", HeadlineSQL("h_in"))
	return strings.ReplaceAll(body, "{{ inputs }}", inputs)
}

// ReadinessScoreSQL runs on the input relation supplied by the reader.
func ReadinessScoreSQL(captures string) string {
	body := macroBody(readinessScoreMacro)
	// Bounded reader inputs are already filtered. Evaluate weighted and raw
	// scores once per date; the multi-profile dbt view keeps predicate pushdown.
	return strings.NewReplacer("{{ captures }}", captures, "{{ materialization }}", "materialized",
		"{{ readiness_band_v1('display_score') }}", ReadinessBandSQL("display_score")).Replace(body)
}

// ReadinessHRVMathSQL scores the HRV observations selected for this reader.
func ReadinessHRVMathSQL(eligibility string) string {
	body := macroBody(readinessHRVMathMacro)
	return strings.ReplaceAll(body, "{{ eligibility }}", eligibility)
}

//go:embed macros/readiness_effective_eligibility_v1.sql
var readinessEffectiveEligibilityMacro string

// ReadinessEffectiveEligibilitySQL projects the immutable ordered score inputs.
func ReadinessEffectiveEligibilitySQL(inputs string) string {
	return strings.ReplaceAll(macroBody(readinessEffectiveEligibilityMacro), "{{ inputs }}", inputs)
}

// ReadinessNightVitalsSQL computes the night window, night heart rate and night HRV of
// readiness formula 5 for every wake date of nights in one pass. The relations follow the
// column contract documented at the top of macros/readiness_night_vitals_v1.sql.
func ReadinessNightVitalsSQL(nights, episodes, points, hrv, epochs string) string {
	body := macroBody(readinessNightVitalsMacro)
	return strings.NewReplacer("{{ nights }}", nights, "{{ episodes }}", episodes, "{{ points }}", points,
		"{{ hrv }}", hrv, "{{ epochs }}", epochs, "{{ step_instant('p.date') }}", StepInstantSQL("p.date")).Replace(body)
}
