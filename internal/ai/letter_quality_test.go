package ai

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"health-receiver/internal/health"
)

func TestFrozenStoryPromptAndWorkoutTimeline(t *testing.T) {
	in := health.AIInsightInput{Date: "2026-12-12", Locale: "ru", Slot: "overall", DayPart: "evening", Story: &health.InsightStory{Theme: "session", IDs: []string{"recent_workout"}}, Facts: []health.DailyInsightNarrativeFact{
		{ID: "recent_workout", Fresh: true, Statement: "Сегодня · Теннис"},
		{ID: "morning_comparison", Fresh: true, Statement: "Утро"},
		{ID: "history_sleep_min_2026-12-11", Fresh: true, Window: "2026-12-11", Statement: "sleep"},
		{ID: "sleep_phase_reference", Fresh: true, Statement: "night"},
		{ID: "today_steps", Statement: "stale"},
	}}
	prompt, b := letterContext(in)
	p := &dailyInsightTestProvider{}
	_, _ = (letterProvider{Provider: p, prompt: prompt}).Generate(t.Context(), ProviderConfig{}, GenerationRequest{ResponseSchema: aiInsightResponseSchema})
	if fmt.Sprintf("%x", sha256.Sum256([]byte(p.request.Prompt))) != "e397743cb4c18cd3f2cec1ea4a337e0fc497eaaef0d45841a5ea16aa20616323" {
		t.Fatal("unexpected change to the frozen author prompt")
	}
	periods := storyTimeline(in, b)
	if len(periods) != 4 || !strings.Contains(string(b.structured), "timeline") || strings.Contains(string(b.structured), "stale") {
		t.Fatal(string(b.structured))
	}
	for i, label := range []string{"2026-12-11", "Прошлая ночь", "Утро", "Сегодня по записям"} {
		if periods[i].Period != label || len(b.sources[periods[i].Sources[0]]) == 0 {
			t.Fatal(periods)
		}
	}
}
func TestBlindDiaryAssessment(t *testing.T) {
	p := &dailyInsightTestProvider{responses: []string{
		`{"verdict":"good","issue":"none","quote":""}`,
		`{"verdict":"edit","issue":"repetition","quote":"Сон"}`,
		`{"verdict":"edit","issue":"generic","quote":"missing"}`,
		`{"verdict":"allow","categories":[]}`,
	}}
	for _, want := range []string{"good", "edit", "unavailable", "unavailable"} {
		got := AssessDiaryCopy(t.Context(), p, ProviderConfig{}, "Сон")
		if got.Verdict != want {
			t.Fatal(got)
		}
	}
	if string(p.request.UserPayload) != `{"text":"Сон"}` || p.request.ResponseSchema != copySchema {
		t.Fatal("wrong quality payload")
	}
}
