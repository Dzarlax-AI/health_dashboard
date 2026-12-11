package dbtmetrics

import (
	"strings"
	"testing"
)

// The Go reader and dbt render the same energy_alpha_factor_v1 body: every macro argument is
// substituted, nothing else changes, and the removal-monotone order statistic is the one used.
func TestEnergyAlphaFactorSQLRendersTheMacro(t *testing.T) {
	got := EnergyAlphaFactorSQL("daily_scores", "$1::text::date", "$2::int", "$4::float8")
	if strings.Contains(got, "{{") || strings.Contains(got, "{%") {
		t.Fatalf("unrendered template left:\n%s", got)
	}
	want := strings.NewReplacer("{{ daily }}", "daily_scores", "{{ target_day }}", "$1::text::date",
		"{{ formula_version }}", "$2::int", "{{ factor }}", "$4::float8").Replace(macroBody(energyAlphaFactorMacro))
	if got != want {
		t.Fatalf("Go rendering differs from the macro body")
	}
	for _, part := range []string{"(array_agg(y.kcal order by y.kcal))[28]", "($1::text::date - 56)::text",
		"coalesce(500.0 / u.usual_kcal, 0.0)", "least(2.0, greatest(0.4,"} {
		if !strings.Contains(got, part) {
			t.Fatalf("rendered factor lacks %q", part)
		}
	}
}
