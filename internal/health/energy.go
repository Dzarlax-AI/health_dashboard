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

// DefaultMorningVerdictBands returns the cold-start thresholds of bands formula 2 (Energy
// revision 6): the morning-capacity scale shares the display edges (below 40 low, below 70
// medium) and 90 for push. They match the energy_calibrated_bands_v2 macro defaults.
func DefaultMorningVerdictBands() VerdictBands {
	return VerdictBands{
		Rest:            40,
		Recovery:        70,
		PushHard:        90,
		Source:          "default",
		CalibrationMode: "default",
		Formula:         2,
	}
}

// EnergyAvailability classifies a bank by its flags (science audit stage 6, rule 7). The morning
// basis is the night: without it (missing_sleep_input) the bank holds the last measured value and
// is preliminary (night_pending) and the verdict is that date's. With the night present the
// morning verdict is final; while no activity of the day has arrived (activity_pending, revision
// 6) the remaining bank equals the morning capacity and is preliminary too: it can only fall as
// data arrives, never because hours are missing.
func EnergyAvailability(flags []string) (availability, reason string) {
	has := func(key string) bool {
		for _, f := range flags {
			if f == key {
				return true
			}
		}
		return false
	}
	switch {
	case has("missing_sleep_input"):
		return "preliminary", "night_pending"
	case has("activity_pending"):
		return "preliminary", "activity_pending"
	}
	return "final", ""
}
