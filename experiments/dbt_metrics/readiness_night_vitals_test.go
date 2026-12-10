package dbtmetrics

import (
	"strings"
	"testing"
)

func TestReadinessNightVitalsSQLResolvesEveryPlaceholder(t *testing.T) {
	sql := ReadinessNightVitalsSQL("n_rel", "e_rel", "p_rel", "h_rel", "x_rel")
	if strings.Contains(sql, "{{") || strings.Contains(sql, "{%") {
		t.Fatalf("unresolved template text in macro body")
	}
	for _, rel := range []string{"n_rel", "e_rel", "p_rel", "h_rel", "x_rel"} {
		if !strings.Contains(sql, rel) {
			t.Fatalf("relation %s not substituted", rel)
		}
	}
}
