package storage

import (
	"context"
	"strconv"
)

// EnergyConfig holds the formula coefficients and personalisation state
// for EnergyBank v2 (and the v2.2 stress-drain extension). Values are
// read lazily from the settings table on every call (matching the
// AIConfig / NotifyConfig pattern); when a key is missing or
// unparseable, the documented default is returned. No pre-seeding into
// the settings table — defaults live in code so a schema with no rows
// still produces correct behaviour, and a missing key cannot diverge
// from its default after a deploy.
//
// Field meanings track ENERGY_BANK.md and STRESS_MEASUREMENT.md:
//   - Alpha: v2.0 calorie drain coefficient (drain ≈ Alpha · active_kcal)
//   - Beta:  v2.2 HR-stress drain coefficient. Multiplied by
//     `sustained_hr_load` z-units to form the autonomic-load drain term.
//     Default 0.8 is the §6 Q3 NON-PRODUCTION sanity anchor — only
//     applied when StressDrainEnabled=true (see EffectiveBeta).
//   - ZThreshold: v2.2 per-hour z-score threshold above which hours
//     contribute to `sustained_hr_load`. Default 0.5 per §4.4; tunable
//     to 0.7-0.8 for desk-heavy lifestyle profiles (§4.4 risk note).
//   - StressDrainEnabled: master gate for the v2.2 β term. Until the
//     §4.5 four-channel validation rubric returns `validated` for the
//     tenant, this stays false and EffectiveBeta returns 0 regardless
//     of Beta. The sustained_hr_load_z input is still computed and
//     written to components JSONB for audit while disabled (PR-8).
//   - AlphaFactor: v2.5 per-user multiplier; Alpha · AlphaFactor is the
//     effective coefficient applied to drain
//   - AlphaFactorSource: provenance for AlphaFactor — "default", "auto"
//     (calibrator-tuned), or "manual" (v3.0 override). Authority order
//     is manual > auto > default; the auto-calibrator skips its run when
//     source = "manual"
//   - FormulaVersion: bumped manually when constants change. Stamped on
//     every snapshot row so backfill never overwrites snapshots from a
//     different formula and week-over-week comparisons stay valid within
//     a version
type EnergyConfig struct {
	Alpha              float64
	Beta               float64
	ZThreshold         float64
	StressDrainEnabled bool
	AlphaFactor        float64
	AlphaFactorSource  string
	FormulaVersion     int
}

// EffectiveAlpha returns the personalised drain coefficient: Alpha
// scaled by AlphaFactor. Callers that want the unscaled base should
// read Alpha directly.
func (c EnergyConfig) EffectiveAlpha() float64 {
	return c.Alpha * c.AlphaFactor
}

// EffectiveBeta returns the live stress-drain coefficient applied by
// the energy_bank_v3 drain. Returns 0 when StressDrainEnabled=false regardless of the
// stored Beta — the two-key design lets us pre-tune Beta and flip
// the master switch in one atomic step after the §4.5 validation
// rubric returns `validated` for the tenant, without leaving Beta
// briefly applied with no audit trail.
//
// Per STRESS_MEASUREMENT.md §6 Q3:
//
//	"Production β_effective remains 0 until the §4.5 four-channel
//	 validation rubric returns `validated` for this user. Until then,
//	 ship with settings.energy.stress_drain_enabled = false: compute
//	 sustained_hr_load_z into `components` for audit, but β_effective
//	 = 0 and the bank does not move on the new term."
func (c EnergyConfig) EffectiveBeta() float64 {
	if !c.StressDrainEnabled {
		return 0
	}
	return c.Beta
}

// DefaultEnergyConfig is the v2.0-launch starting point. Constants
// validated empirically on 31 days of historical data — see
// ENERGY_BANK.md § Validation. The v2.2 fields use the
// STRESS_MEASUREMENT.md §6 Q3 non-production placeholder values for
// Beta (0.8) and ZThreshold (0.5); StressDrainEnabled stays false
// until the §4.5 validation rubric clears it per tenant.
// Deliberately not exported as a `var` so callers can't mutate it.
func DefaultEnergyConfig() EnergyConfig {
	return EnergyConfig{
		Alpha:              0.08,
		Beta:               0.8,
		ZThreshold:         0.5,
		StressDrainEnabled: false,
		AlphaFactor:        1.0,
		AlphaFactorSource:  "default",
		// FormulaVersion 2 = the drain accepts the v2.2
		// sustained_hr_load term. Bank values are identical to
		// FormulaVersion 1 when StressDrainEnabled=false (β=0 zeroes
		// the new term), so the bump doesn't shift history for
		// tenants who haven't enabled stress drain. The version
		// stamp lets calibration tooling (PR-11) distinguish "this
		// snapshot was computed by a formula that COULD apply β"
		// from "this snapshot pre-dates the v2.2 audit trail".
		// Version 3 makes missing-day fallback causal: retrospective
		// snapshots never borrow observations from a future date.
		// Version 4 treats a missing sleep_awake on a night that has
		// sleep_total as a structural zero (hourly rows with
		// sleep_awake = 0 are filtered by qty > 0), so a clean night is
		// no longer imputed. Applies forward only; history is not recomputed.
		// Version 5 (science audit): the duration term is min(1, total/need) with
		// need = the manual sleep goal effective that day else 7 h; awake time
		// that was not recorded drops the efficiency factor instead of being a
		// structural zero; a night with no sleep input holds the bank (flag
		// missing_sleep_input) instead of being imputed. Forward only.
		// Version 6 (science audit stage 6): no sleep-stage structure factor (D-16);
		// the default drain factor is normalised to the median active kcal of
		// D-56..D-1, 500 / median clamped to [0.4, 2.0] from 14 measured days (D-23);
		// the target day's unknown kcal is pending (drain 0, activity_pending), not a
		// full-day average (load #8); the step reports morning_capacity (D-14).
		FormulaVersion: 6,
	}
}

// GetEnergyConfig reads the EnergyBank v2 configuration from the
// settings table, falling back to DefaultEnergyConfig() for any key
// that is missing or unparseable. Safe to call on a fresh schema.
//
// AlphaFactorSource is whitelisted: a typo or stale value left in the
// settings table cannot silently break the authority order
// (manual > auto > default) the v2.5 calibrator depends on. Anything
// outside the whitelist falls back to the default.
func (s *DB) GetEnergyConfig() EnergyConfig {
	d := DefaultEnergyConfig()
	src := s.GetSetting("energy.alpha_factor_source", d.AlphaFactorSource)
	switch src {
	case "default", "auto", "manual":
	default:
		src = d.AlphaFactorSource
	}
	return EnergyConfig{
		Alpha:              getSettingFloat(s, "energy.alpha", d.Alpha),
		Beta:               getSettingFloat(s, "energy.beta", d.Beta),
		ZThreshold:         getSettingFloat(s, "energy.z_threshold", d.ZThreshold),
		StressDrainEnabled: getSettingBool(s, "energy.stress_drain_enabled", d.StressDrainEnabled),
		AlphaFactor:        getSettingFloat(s, "energy.alpha_factor", d.AlphaFactor),
		AlphaFactorSource:  src,
		FormulaVersion:     getSettingInt(s, "energy.formula_version", d.FormulaVersion),
	}
}

var energyConfigKeys = []string{
	"energy.alpha_factor_source", "energy.alpha", "energy.beta", "energy.z_threshold",
	"energy.stress_drain_enabled", "energy.alpha_factor", "energy.formula_version",
}

// energyConfigStrict is GetEnergyConfig with its database errors returned: one
// settings query, the same defaults and parsing for a missing or unparseable
// value. GetEnergyConfig substitutes defaults for a failed read, which inside a
// maintenance unit would hide a deadlock (or any error that aborts the
// transaction) behind a later 25P02 instead of stepping the unit down.
func (s *DB) energyConfigStrict(ctx context.Context) (EnergyConfig, error) {
	rows, err := s.pool.Query(ctx, `SELECT key, value FROM settings WHERE key = ANY($1::text[])`, energyConfigKeys)
	if err != nil {
		return EnergyConfig{}, err
	}
	raw := make(map[string]string, len(energyConfigKeys))
	for rows.Next() {
		var key string
		var value *string
		if err := rows.Scan(&key, &value); err != nil {
			rows.Close()
			return EnergyConfig{}, err
		}
		if value != nil {
			raw[key] = *value
		}
	}
	if err := rows.Err(); err != nil {
		return EnergyConfig{}, err
	}
	d := DefaultEnergyConfig()
	floatOf := func(key string, fallback float64) float64 {
		if n, err := strconv.ParseFloat(raw[key], 64); raw[key] != "" && err == nil {
			return n
		}
		return fallback
	}
	src := raw["energy.alpha_factor_source"]
	switch src {
	case "default", "auto", "manual":
	default:
		src = d.AlphaFactorSource
	}
	formula := d.FormulaVersion
	if n, err := strconv.Atoi(raw["energy.formula_version"]); raw["energy.formula_version"] != "" && err == nil {
		formula = n
	}
	return EnergyConfig{
		Alpha:              floatOf("energy.alpha", d.Alpha),
		Beta:               floatOf("energy.beta", d.Beta),
		ZThreshold:         floatOf("energy.z_threshold", d.ZThreshold),
		StressDrainEnabled: parseSettingBool(raw["energy.stress_drain_enabled"], d.StressDrainEnabled),
		AlphaFactor:        floatOf("energy.alpha_factor", d.AlphaFactor),
		AlphaFactorSource:  src,
		FormulaVersion:     formula,
	}, nil
}

// energyConfigFor reads the configuration for a computation. Inside a
// maintenance unit (a tx-bound handle) a read error is returned so the runner
// classifies it; elsewhere the historical default-on-error behaviour stays.
func (s *DB) energyConfigFor(ctx context.Context) (EnergyConfig, error) {
	if s.inMaintenanceUnit() {
		return s.energyConfigStrict(ctx)
	}
	return s.GetEnergyConfig(), nil
}

func getSettingFloat(s *DB, key string, fallback float64) float64 {
	v := s.GetSetting(key, "")
	if v == "" {
		return fallback
	}
	if n, err := strconv.ParseFloat(v, 64); err == nil {
		return n
	}
	return fallback
}
