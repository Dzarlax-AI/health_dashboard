package storage

import dbtmetrics "health-receiver/experiments/dbt_metrics"

// The retired per-read Energy bank (model A, energy_legacy formula 4). The
// briefing no longer evaluates it; the macro stays for the archived dbt model
// and the replay of old energy_legacy receipts, and these tests keep it honest.
const legacyBankInputsSQL = `with selected as (select ''::text as profile, ''::text as capture_id,
	$1::integer as readiness,$2::text as headline,$3::float8[] as sleep,$4::float8[] as hrv,$5::float8[] as rhr,
	$6::float8 as steps,$7::float8 as usual_steps,$8::float8 as kcal,$9::float8 as usual_kcal,
	$10::float8 as hrv_z_in,$11::float8 as rhr_z_in,$12::float8 as rhr_base_in),
`

var legacyBankSQL = legacyBankInputsSQL + `legacy as (` + dbtmetrics.EnergyLegacyFormula4SQL("selected") + `)
`

// Earlier receipts keep their original verdicts through the versioned dbt model.
const energyLegacyFormulaVersion = 4

const legacyBankSelectSQL = `select capacity,current,drained,strain,stress,hrv_z,rhr_base,verdict,reason from legacy where state='available'`
