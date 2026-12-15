package ai

import (
	"context"
	"health-receiver/internal/health"
	"strings"
	"testing"
)

func TestLetterRepairsReferencesAndKeepsWorkoutSeparate(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-10-10", Locale: "ru", DayPart: "evening", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_energy_change", Fresh: true, EditorSummary: "Запас сил уменьшился."},
		{ID: "recent_workout", Fresh: true, EditorSummary: "Теннис.", Meaning: "latest_completed_workout"},
	}}
	draft := `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"К вечеру запас сил уменьшился.","fact_ids":["A"],"alternative_action":""}}`
	allow := `{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`
	p := &dailyInsightTestProvider{responses: []string{strings.Replace(draft, "уменьшился.", "уменьшился (A, B).", 1), draft, allow}}
	result, err := GenerateLetter(context.Background(), p, ProviderConfig{}, in, nil)
	if err != nil || result.Insight == nil || len(p.requests) != 3 {
		t.Fatal(err, len(p.requests))
	}
	if strings.Contains(string(p.requests[0].UserPayload), "Теннис") || !strings.Contains(string(p.requests[1].UserPayload), "local_editorial_citation") || strings.Contains(string(p.requests[2].UserPayload), "Draft") || result.Insight.FactIDs[0] != "today_energy_change" {
		t.Fatal("writer and reviewer evidence mixed")
	}
}
