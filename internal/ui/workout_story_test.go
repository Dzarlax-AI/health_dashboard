package ui

import (
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
	"testing"
)

func TestWorkoutStoryExactRead(t *testing.T) {
	snap := &health.DailyInsightSnapshot{Date: "2026-12-14", Primary: health.DailyInsight{State: "insight"}, RecentWorkout: &health.DailyInsightNarrativeFact{ID: "recent_workout", Fresh: true, Statement: "Tennis today."}, Domains: []health.DailyInsightDomain{{Key: "sleep", DataState: "fresh", Insight: health.DailyInsight{State: "insight"}}}, NarrativeFacts: []health.DailyInsightNarrativeFact{{ID: "sleep_fact", Domain: "sleep", Fresh: true, Statement: "Recorded sleep"}}}
	in, ok := health.BuildAIInsightInput(snap, "en", "overall", []health.AIInsightSibling{{Slot: "sleep", State: "ready", Text: "Other text"}})
	if !ok || len(in.Siblings) != 0 {
		t.Fatal("must not wait for prose")
	}
	h := health.AIInsightInputHash(in)
	entry := storage.DailyInsightNarrativeSlot{GenerationState: "ready", MaterialInputHash: h, NarrativeInputHash: h, ProviderFingerprint: "reviewed", Narrative: []byte(`{"version":"today-ai-insight-v1","locale":"en","slot":"overall","insight":{"text":"Your tennis session was recorded today.","fact_ids":["recent_workout"]}}`)}
	check := func(fp string, want bool) {
		t.Helper()
		out, _, err := resolveTodayAIInsights(snap, "en", fp, map[string]storage.DailyInsightNarrativeSlot{"overall": entry})
		if err != nil || (out.AIInsight != nil) != want || snap.AIInsight != nil {
			t.Fatal("unexpected cache read", err)
		}
	}
	check("reviewed", true)
	check("old", false)
	snap.RecentWorkout.Statement = "New session."
	check("reviewed", false)
}
