package dbtmetrics

import (
	_ "embed"
	"strings"
)

//go:embed macros/energy_bank_v3.sql
var energyBankMacro string

// EnergyBankSQL uses caller-owned SQL relations with the run and day schemas
// expected by the dbt model. Neither argument is a request parameter.
func EnergyBankSQL(runs, days string) string {
	body := macroBody(energyBankMacro)
	return strings.NewReplacer("{{ runs }}", runs, "{{ days }}", days).Replace(body)
}

//go:embed macros/energy_verdict_bands_v1.sql
var energyBandMacro string

//go:embed macros/energy_calibrated_bands_v1.sql
var energyCalibrationMacro string

// EnergyVerdictBandsSQL returns the calibration CTEs following a decisions CTE.
func EnergyVerdictBandsSQL(history string) string {
	body := macroBody(energyBandMacro)
	return strings.NewReplacer("{{ history }}", history, "{{ energy_calibrated_bands_v1() }}", macroBody(energyCalibrationMacro)).Replace(body)
}

//go:embed macros/energy_guidance_v1.sql
var energyGuidanceSQLMacro string

// EnergyGuidanceSQL evaluates the dbt model on a caller-owned dated input relation.
func EnergyGuidanceSQL(bands string) string {
	body := macroBody(energyGuidanceSQLMacro)
	return strings.ReplaceAll(body, "{{ bands }}", bands)
}

//go:embed macros/energy_legacy_v1.sql
var energyLegacySQLMacro string

// EnergyLegacySQL evaluates the dbt model on a caller-owned dated input relation.
func EnergyLegacySQL(inputs string) string {
	body := macroBody(energyLegacySQLMacro)
	return strings.ReplaceAll(body, "{{ inputs }}", inputs)
}

//go:embed macros/energy_legacy_v1_f1.sql
var energyLegacyF1SQLMacro string

// EnergyLegacyFormula1SQL evaluates the formula 1 model (baselines computed from the daily arrays) on a
// caller-owned dated input relation with the capture schema of fixtures/energy_capture.sql (legacy).
func EnergyLegacyFormula1SQL(inputs string) string {
	body := macroBody(energyLegacyF1SQLMacro)
	return strings.ReplaceAll(body, "{{ inputs }}", inputs)
}

//go:embed macros/energy_alpha_factor_v1.sql
var energyAlphaFactorMacro string

// EnergyAlphaFactorSQL returns one row (usual_kcal, usual_kcal_days, factor): the drain factor of
// the run (formula revision 6: normalised to the 28th smallest measured active kcal of D-56..D-1,
// so missing days never raise it; see the macro). daily is a
// caller-owned relation with text `date` and `calories`; targetDay, formulaVersion and factor are
// caller-owned SQL expressions, never request text.
func EnergyAlphaFactorSQL(daily, targetDay, formulaVersion, factor string) string {
	body := macroBody(energyAlphaFactorMacro)
	return strings.NewReplacer("{{ daily }}", daily, "{{ target_day }}", targetDay,
		"{{ formula_version }}", formulaVersion, "{{ factor }}", factor).Replace(body)
}

//go:embed macros/energy_verdict_bands_v2.sql
var energyBandV2Macro string

//go:embed macros/energy_calibrated_bands_v2.sql
var energyCalibrationV2Macro string

// EnergyVerdictBandsV2SQL returns the formula 2 calibration CTEs (morning capacity) following a
// decisions CTE. history must carry day, ts_bucket, computed_at, formula_version, bank,
// drain_delta, components and flags.
func EnergyVerdictBandsV2SQL(history string) string {
	body := macroBody(energyBandV2Macro)
	return strings.NewReplacer("{{ history }}", history, "{{ energy_calibrated_bands_v2() }}", macroBody(energyCalibrationV2Macro)).Replace(body)
}

// EnergyCalibratedBandsV2SQL returns the formula 2 percentile CTEs following decisions and samples CTEs.
func EnergyCalibratedBandsV2SQL() string {
	return macroBody(energyCalibrationV2Macro)
}

//go:embed macros/energy_guidance_v2.sql
var energyGuidanceV2SQLMacro string

// EnergyGuidanceV2SQL evaluates the formula 2 verdict (morning capacity) on a caller-owned relation.
func EnergyGuidanceV2SQL(bands string) string {
	body := macroBody(energyGuidanceV2SQLMacro)
	return strings.ReplaceAll(body, "{{ bands }}", bands)
}

//go:embed macros/energy_legacy_v1_f3.sql
var energyLegacyF3SQLMacro string

// EnergyLegacyFormula3SQL evaluates the formula 3 daily fallback (availability from the night
// basis, verdict on the morning capacity, no push_hard) on a caller-owned relation with the
// formula 2 input schema.
func EnergyLegacyFormula3SQL(inputs string) string {
	body := macroBody(energyLegacyF3SQLMacro)
	return strings.ReplaceAll(body, "{{ inputs }}", inputs)
}

//go:embed macros/energy_legacy_v1_f4.sql
var energyLegacyF4SQLMacro string

// EnergyLegacyFormula4SQL keeps formula 3 progress and judges capacity alone.
func EnergyLegacyFormula4SQL(inputs string) string {
	return strings.ReplaceAll(macroBody(energyLegacyF4SQLMacro), "{{ energy_legacy_v1_f3(inputs) }}", EnergyLegacyFormula3SQL(inputs))
}

//go:embed macros/energy_morning_guidance.sql
var energyMorningGuidanceMacro string

// EnergyMorningGuidanceSQL uses the original safety overrides and calibrated
// bands without a second, independent penalty for a single HRV observation.
func EnergyMorningGuidanceSQL(bands string) string {
	return strings.NewReplacer("{{ bands }}", bands, "{{ energy_guidance_v2('morning') }}", EnergyGuidanceV2SQL("morning")).Replace(macroBody(energyMorningGuidanceMacro))
}
