package health

// EnergyBank v2 — the bank window clamp.
//
// The bank formulas (sleep quality, drain, asymptotic restore, 14-day forward
// iteration, imputation) live in the dbt macro energy_bank_v3, the verdict in
// energy_guidance_v1 and the cold-start daily fallback in energy_legacy_v1;
// storage only supplies inputs and persists snapshots. The former Go
// implementations are deleted; their results are pinned in
// experiments/dbt_metrics/fixtures/golden/energy_*_cases.json.gz.
//
// Design rationale and validation: ENERGY_BANK.md.

// ClampSignedBank enforces the [-50, 100] window on the signed bank
// stored in the DB. Above 100 the formula is mathematically incapable
// of overshooting (see the asymptotic restore in energy_bank_v3), so the upper
// clamp catches only floating-point drift; below -50 the signal
// saturates and further integration is noise.
//
// The API/UI layer applies a separate [0, 100] clamp before display —
// users shouldn't see scary minus numbers — but the AI prompt path
// reads the signed value directly so it can frame a sustained deficit
// as "you're in the hole".
func ClampSignedBank(bank float64) float64 {
	if bank < -50 {
		return -50
	}
	if bank > 100 {
		return 100
	}
	return bank
}
