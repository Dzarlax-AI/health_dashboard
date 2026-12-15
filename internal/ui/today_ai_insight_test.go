package ui

import (
	"encoding/json"
	"testing"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

func TestTodayReadySleepSurvivesFailedOverall(t *testing.T) {
	snap := &health.DailyInsightSnapshot{Domains: []health.DailyInsightDomain{{Key: "sleep"}}}
	rendered, err := health.ApplyAIInsightSlot(snap, "sleep", &health.DailyInsightAIInsight{Text: "Этой ночью сна было чуть меньше."})
	if err != nil {
		t.Fatal(err)
	}
	resp := clientapi.TodayInsightsResponse{DailyInsightSnapshot: snap, Generation: clientapi.TodayInsightsGeneration{Slots: disabledTodayInsightNarrativeSlots(true)}}
	applyTodayAIInsights(&resp, rendered, []clientapi.TodayInsightSlotGeneration{{Key: "sleep", State: storage.DailyInsightStateReady, FreshForSnapshot: true}, {Key: "overall", State: "failed"}})
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var got clientapi.TodayInsightsResponse
	if err = json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Generation.State != "failed" || got.Generation.Slots[0].Key != "overall" || got.Generation.Slots[1].State != "ready" || got.AIInsight != nil || got.Domains[0].AIInsight == nil || got.Domains[0].AIInsight.Text != rendered.Domains[0].AIInsight.Text || snap.Domains[0].AIInsight != nil {
		t.Fatal("domain insight lost or promoted to overall")
	}
}
