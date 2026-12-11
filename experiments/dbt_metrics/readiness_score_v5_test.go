package dbtmetrics

import (
	"strings"
	"testing"
)

func TestReadinessScoreV5SQLResolvesEveryPlaceholder(t *testing.T) {
	sql := ReadinessScoreV5SQL("cap_rel")
	if strings.Contains(sql, "{{") || strings.Contains(sql, "{%") {
		t.Fatalf("unresolved template text in macro body")
	}
	if !strings.Contains(sql, "cap_rel") {
		t.Fatal("captures relation not substituted")
	}
	v2 := ReadinessBaselineStateV2SQL("b_rel")
	if strings.Contains(v2, "{{") || !strings.Contains(v2, "b_rel") {
		t.Fatal("baseline state v2 placeholders unresolved")
	}
}

func TestReadinessScoreV6SQLResolvesEveryPlaceholder(t *testing.T) {
	sql := ReadinessScoreV6SQL("cap_rel")
	if strings.Contains(sql, "{{") || strings.Contains(sql, "{%") {
		t.Fatalf("unresolved template text in macro body")
	}
	if !strings.Contains(sql, "cap_rel") || !strings.Contains(sql, "ln(") {
		t.Fatal("captures relation not substituted or no ln scale")
	}
}

func TestReadinessScoreV7SQLResolvesEveryPlaceholder(t *testing.T) {
	for name, sql := range map[string]string{"score": ReadinessScoreV7SQL("cap_rel"), "headline": ReadinessHeadlineV6SQL("cap_rel")} {
		if strings.Contains(sql, "{{") || strings.Contains(sql, "{%") {
			t.Fatalf("%s: unresolved template text in macro body", name)
		}
		if !strings.Contains(sql, "cap_rel") {
			t.Fatalf("%s: captures relation not substituted", name)
		}
	}
	if !strings.Contains(ReadinessScoreV7SQL("x"), "fresh_min_nights") || !strings.Contains(HeadlineV3SQL("x"), "nb_fresh") {
		t.Fatal("formula 7 without the freshness rule")
	}
}
