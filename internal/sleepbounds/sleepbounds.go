// Package sleepbounds holds sleep thresholds shared by Go and dbt. It is a
// leaf package (no imports) so that both internal/health and the dbt runtime
// adapters can depend on it without an import cycle.
package sleepbounds

// PlausibleMinHours is the lower bound for a night that is real sleep rather
// than a fragment. dbt mirrors it as the macro sleep_plausible_min_hours()
// (experiments/dbt_metrics/macros/sleep_plausible_min_hours.sql), resolved by
// experiments/dbt_metrics macroBody. A 3.0–3.95 h night is a real short night;
// excluding it from recovery would hide exactly the worst nights.
const PlausibleMinHours = 3.0
