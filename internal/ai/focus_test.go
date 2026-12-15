package ai

import (
	"context"
	"fmt"
	"health-receiver/internal/health"
	"strings"
	"testing"
)

func TestFocusPair(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-12-14", Slot: "overall", Locale: "ru", Facts: []health.DailyInsightNarrativeFact{
		{ID: "recent_workout", Fresh: true, Domain: "activity", EditorSummary: "Сегодня ходьба.", Statement: "walking"},
		{ID: "today_workout_2", Fresh: true, Domain: "activity", EditorSummary: "Сегодня теннис.", Statement: "tennis"},
		{ID: "today_load", Fresh: true, Domain: "activity", EditorSummary: "Лишняя запись.", Statement: "full_evidence"},
	}}
	s := PickFocus(in, []string{"private_history"})
	if s.Topic != "workout" || len(s.brief.Observations) != 2 {
		t.Fatal(s.Topic)
	}
	_, data, _ := s.brief.request(&insightRepair{})
	for _, bad := range []string{"private_history", "Лишняя", "full_evidence", "recent_workout"} {
		if strings.Contains(string(data), bad) {
			t.Fatal(bad)
		}
	}
	if !strings.Contains(string(data), "теннис") {
		t.Fatal("second activity lost")
	}
	p := &dailyInsightTestProvider{responses: []string{
		fmt.Sprintf(`{"version":%q,"locale":"ru","slot":"overall","insight":{"text":"Сегодня были теннис и ходьба.","fact_ids":["A","B"],"alternative_action":""}}`, health.AIInsightVersion),
		fmt.Sprintf(`{"version":%q,"verdict":"reject","categories":["unsupported_fact_or_number"],"offending_excerpt":"ходьба"}`, aiInsightSafetyVersion),
	}}
	d, quote := s.Run(context.Background(), p, ProviderConfig{})
	if quote != "ходьба" || d.Status != "unsupported_fact_or_number" || len(p.requests) != 2 || !strings.Contains(string(p.requests[1].UserPayload), "full_evidence") {
		t.Fatal(d, quote)
	}
	for _, ids := range [][]string{{"A"}, {"A", "B", "Z"}} {
		section := &health.AIInsightSection{FactIDs: ids}
		s.brief.expand(section)
		if section.FactIDs[0] != "" {
			t.Fatal("invalid citation accepted")
		}
	}
	in.Facts = in.Facts[2:]
	if PickFocus(in, nil).Topic != "rhythm" {
		t.Fatal("fallback without MCP")
	}
	in.Facts[0].Fresh = false
	if PickFocus(in, nil).Topic != "" {
		t.Fatal("stale")
	}
}

func TestFocusLateActivity(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-12-14", Slot: "overall", Locale: "ru", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_load", Fresh: true, EditorSummary: "Highest recorded active energy among completed hours during evening"},
		{ID: "energy_same_hour", Fresh: true, EditorSummary: "Current energy is below the personal median for this time of day."},
		{ID: "prior_workout_2", Fresh: true, Meaning: "completed session on 2026-12-13", EditorSummary: "Ходьба."},
		{ID: "morning_comparison", Fresh: true, EditorSummary: "С утра лучше."},
	}}
	if s := PickFocus(in, nil); s.Topic != "late_activity" || len(s.brief.Observations) != 2 {
		t.Fatal(s.Topic)
	}
}
