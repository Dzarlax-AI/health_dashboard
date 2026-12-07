package storage

import "testing"

func TestInsightPhrasingDisabledByDefault(t *testing.T) {
	t.Setenv("HEALTH_INSIGHT_PHRASING_ENABLED", "")
	if InsightPhrasingEnabled() {
		t.Fatal("AI phrasing must ship disabled")
	}
	t.Setenv("HEALTH_INSIGHT_PHRASING_ENABLED", "1")
	if !InsightPhrasingEnabled() {
		t.Fatal("flag =1 must enable")
	}
}
