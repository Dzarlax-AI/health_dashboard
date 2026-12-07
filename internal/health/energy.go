package health

// The action verdict and the daily fallback bank are computed by the dbt macros
// energy_guidance_v1 and energy_legacy_v1; only the cold-start bands remain here.

// DefaultV2VerdictBands returns the cold-start thresholds for v2 bank.
// Derived empirically from a single reference user's 459-day backfilled
// `energy_snapshots` distribution (2025-01-28 → 2026-05-11, Europe/
// Belgrade): p20=15, p50=41, p80=55. These are NOT population norms —
// they're a starting point. Once a tenant accumulates ≥30 non-imputed
// distinct eligible local dates their own percentiles take over (see
// storage.ComputeUserVerdictBands).
//
// The defaults are biased toward this one user's profile (moderate
// activity tech worker). Sedentary users will see "push_hard" more
// often than warranted; high-volume athletes will see "rest" too
// often. The personal calibration kicks in at ≥30 days and corrects
// this, so the cold-start bias only affects the first month of any
// new tenant.
func DefaultV2VerdictBands() VerdictBands {
	return VerdictBands{
		Rest:            15,
		Recovery:        41,
		PushHard:        55,
		Source:          "default",
		CalibrationMode: "default",
	}
}
