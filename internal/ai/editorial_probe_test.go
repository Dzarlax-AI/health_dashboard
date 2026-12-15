//go:build insightpilot

package ai

import (
	"context"
	"strings"
	"testing"

	"health-receiver/internal/health"
)

func TestPilotEditsAreIndependentlyChecked(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Locale: "ru", Slot: "overall", Date: "2026-10-20", Facts: []health.DailyInsightNarrativeFact{{ID: "recent_workout", Fresh: true, Meaning: "completed_session_only", Statement: "Теннис · 58 мин. Сравнение с прошлой игрой. Длительность больше."}}}
	p := &dailyInsightTestProvider{response: `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Эта игра в теннис длилась дольше предыдущей.","fact_ids":["A"],"alternative_action":""}}`}
	p.responses = []string{p.response, `{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`}
	draft := GenerateEditorialDraft(context.Background(), p, ProviderConfig{}, in, nil, "brief")
	if len(p.requests) != 2 || draft.Status != "ready" || !draft.CanEdit() {
		t.Fatal(draft.Status, len(p.requests))
	}
	if strings.Contains(string(p.requests[0].UserPayload), "58 мин") || !strings.Contains(string(p.requests[1].UserPayload), "58 мин") || draft.Section.FactIDs[0] != "A" {
		t.Fatal("evidence mismatch")
	}
	p2 := &dailyInsightTestProvider{responses: []string{p.response, `{"version":"today-ai-insight-review-v6","verdict":"reject","categories":["unsupported_fact_or_number"]}`}}
	edited := GenerateEditorialDraft(context.Background(), p2, ProviderConfig{}, in, &draft, "brief")
	if edited.Status == "ready" || len(p2.requests) != 2 || !strings.Contains(string(p2.requests[0].UserPayload), "Draft") || strings.Contains(string(p2.requests[1].UserPayload), "Draft") {
		t.Fatal("editor bypassed independent review")
	}
	draft.Status = "unsupported_personalization,unsafe_medical"
	if draft.CanEdit() {
		t.Fatal("terminal category allowed retry")
	}
}

func TestThreadFollowsOnlyRecordedYesterday(t *testing.T) {
	in := health.AIInsightInput{Date: "2026-10-20", Locale: "ru", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
		{ID: "prior_workout_2", Fresh: true, Meaning: "completed session on 2026-10-19", EditorSummary: "Теннис."},
		{ID: "morning_comparison", Fresh: true, EditorSummary: "Восстановление выше вчерашнего."},
		{ID: "today_energy_change", Fresh: true, EditorSummary: "Энергии меньше."},
	}}
	b := threadBrief(in)
	if len(b.Observations) != 2 || !strings.Contains(string(b.structured), "Теннис") || !b.Observations[0].Required {
		t.Fatal("missing continuation")
	}
	in.Facts[0].Meaning = "completed session on 2026-10-18"
	if strings.Contains(string(threadBrief(in).structured), "Теннис") {
		t.Fatal("stale session")
	}
	in.Facts = nil
	if len(threadBrief(in).Observations) != 0 {
		t.Fatal("invented missing facts")
	}
}

func TestEveningWorkoutSeparation(t *testing.T) {
	in := health.AIInsightInput{Date: "2026-10-20", Locale: "ru", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_workout_1", Fresh: true, EditorSummary: "Теннис."},
		{ID: "today_energy_change", Fresh: true, EditorSummary: "Запас сил изменился."},
	}}
	if strings.Contains(string(eveningLetter(in, true).structured), "Теннис") || !strings.Contains(string(eveningLetter(in, false).structured), "Теннис") {
		t.Fatal("incorrect separation")
	}
	in.Facts = in.Facts[:1]
	if !strings.Contains(string(eveningLetter(in, true).structured), "Теннис") {
		t.Fatal("lost only available observation")
	}
}

func TestThreadRequiresEnergyPathEvenWhenChangeCited(t *testing.T) {
	b := threadBrief(health.AIInsightInput{Date: "2026-12-15", Slot: "overall", Locale: "ru", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_energy_path", Fresh: true, EditorSummary: "Снижение вечером."},
		{ID: "today_energy_change", Fresh: true, EditorSummary: "Энергии меньше."},
	}})
	if len(b.Observations) != 2 || b.sources["A"][0] != "today_energy_path" {
		t.Fatal(string(b.structured))
	}
	section := &health.AIInsightSection{FactIDs: []string{"B"}}
	b.expand(section)
	if len(section.FactIDs) != 1 || section.FactIDs[0] != "" {
		t.Fatal("missing required energy path accepted")
	}
}
