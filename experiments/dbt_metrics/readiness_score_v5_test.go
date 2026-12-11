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
