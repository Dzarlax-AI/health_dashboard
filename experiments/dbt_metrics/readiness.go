package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/readiness_score_v1.sql
var readinessScoreMacro string

//go:embed macros/readiness_score_v4.sql
var readinessScoreV4Macro string

//go:embed macros/readiness_score_v5.sql
var readinessScoreV5Macro string

//go:embed macros/readiness_score_v6.sql
var readinessScoreV6Macro string

//go:embed macros/readiness_score_v7.sql
var readinessScoreV7Macro string

//go:embed macros/readiness_score_v8.sql
var readinessScoreV8Macro string

//go:embed macros/readiness_headline_v6.sql
var readinessHeadlineV6Macro string

//go:embed macros/readiness_headline_v4.sql
var readinessHeadlineV4Macro string

//go:embed macros/readiness_headline_v5.sql
var readinessHeadlineV5Macro string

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

// ReadinessScoreV5SQL runs readiness formula 5 on the input relation supplied by the reader.
// Required columns of captures: case_id (unique), profile, target_date, reader, captured, sleep,
// sleep_present, low_sleep_quality, illness, headline, night_hr and night_hrv (jsonb arrays of
// night objects {date,value,n,coverage_h,device,epoch,method,points_version}, any order) and
// night_hrv_quality. The output carries every readiness_v3_columns() column plus
// components_used, components_total, components_basis and the night channel facts documented
// at the top of macros/readiness_score_v5.sql.
func ReadinessScoreV5SQL(captures string) string {
	body := macroBody(readinessScoreV5Macro)
	return strings.NewReplacer("{{ captures }}", captures, "{{ materialization }}", "materialized",
		"{{ readiness_band_v1('display_score') }}", ReadinessBandSQL("display_score")).Replace(body)
}

// ReadinessScoreV6SQL runs readiness formula 6 on the input relation supplied by the reader. The input columns
// and the output are those of ReadinessScoreV5SQL; the only change is the HRV z on the natural-log scale
// (macros/readiness_score_v6.sql).
func ReadinessScoreV6SQL(captures string) string {
	body := macroBody(readinessScoreV6Macro)
	return strings.NewReplacer("{{ captures }}", captures, "{{ materialization }}", "materialized",
		"{{ readiness_band_v1('display_score') }}", ReadinessBandSQL("display_score")).Replace(body)
}

// ReadinessScoreV7SQL runs readiness formula 7 on the input relation supplied by the reader: formula 6 with the
// heart-rate spread floor of the shared night baseline, baseline freshness and value > 0 on both channels
// (macros/readiness_score_v7.sql). Input columns as ReadinessScoreV5SQL; the output adds rhr_z_today,
// rhr_z_trend, rhr_fresh_n and hrv_fresh_n.
func ReadinessScoreV7SQL(captures string) string {
	body := macroBody(readinessScoreV7Macro)
	return strings.NewReplacer("{{ captures }}", captures, "{{ materialization }}", "materialized",
		"{{ readiness_band_v1('display_score') }}", ReadinessBandSQL("display_score")).Replace(body)
}

// ReadinessScoreV8SQL runs readiness formula 8 on the input relation supplied by the reader: formula 7 without
// the long-sleep penalty and with today's night counted once in the sleep z (macros/readiness_score_v8.sql, science
// audit stage 7). Input columns as ReadinessScoreV7SQL; the output adds sleep_z_today, sleep_z_trend, sleep_prior6.
func ReadinessScoreV8SQL(captures string) string {
	body := macroBody(readinessScoreV8Macro)
	return strings.NewReplacer("{{ captures }}", captures, "{{ materialization }}", "materialized",
		"{{ readiness_band_v1('display_score') }}", ReadinessBandSQL("display_score")).Replace(body)
}

// ReadinessHeadlineV6SQL decides the headline key of every row of inputs (columns of ReadinessHeadlineV5SQL)
// with headline_v3, the headline of readiness formula 7.
func ReadinessHeadlineV6SQL(inputs string) string {
	body := macroBody(readinessHeadlineV6Macro)
	body = strings.ReplaceAll(body, "{{ headline_v3('h_in') }}", HeadlineV3SQL("h_in"))
	return strings.ReplaceAll(body, "{{ inputs }}", inputs)
}

// ReadinessHeadlineV4SQL decides the headline key of every row of inputs
// (case_id, h_rhr, h_hrv, h_sleep, h_awake) with headline_v1.
func ReadinessHeadlineV4SQL(inputs string) string {
	body := macroBody(readinessHeadlineV4Macro)
	body = strings.ReplaceAll(body, "{{ headline_v1('h_in') }}", HeadlineSQL("h_in"))
	return strings.ReplaceAll(body, "{{ inputs }}", inputs)
}

// ReadinessHeadlineV5SQL decides the headline key of every row of inputs (case_id, target_date, night_hr,
// night_hrv, h_sleep, h_awake) with headline_v2, the headline of readiness formula 5.
func ReadinessHeadlineV5SQL(inputs string) string {
	body := macroBody(readinessHeadlineV5Macro)
	body = strings.ReplaceAll(body, "{{ headline_v2('h_in') }}", HeadlineV2SQL("h_in"))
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
	return readinessNightVitalsSQL(nights, episodes, points, hrv, epochs, "", "night_seg")
}

func readinessNightVitalsSQL(nights, episodes, points, hrv, epochs, extraColumns, boundsSource string) string {
	body := macroBody(readinessNightVitalsMacro)
	return strings.NewReplacer("{{ nights }}", nights, "{{ episodes }}", episodes, "{{ points }}", points,
		"{{ hrv }}", hrv, "{{ epochs }}", epochs, "{{ extra_columns }}", extraColumns, "{{ bounds_source }}", boundsSource,
		"{{ step_instant('p.date') }}", StepInstantSQL("p.date")).Replace(body)
}
