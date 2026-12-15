package insightprobe

import (
	"context"
	"health-receiver/internal/ai"
	"health-receiver/internal/health"
	"testing"
)

type writer struct{ ai.Provider }

func (writer) Generate(context.Context, ai.ProviderConfig, ai.GenerationRequest) (ai.GenerationResult, error) {
	return ai.GenerationResult{Text: `{"insight":{"text":"Rejected example","fact_ids":["private"]},"extra":"hidden"}`}, nil
}
func TestRejectedDraftIsPrivate(t *testing.T) {
	in := health.AIInsightInput{Date: "2026-12-14", Version: health.AIInsightInputVersion, Locale: "ru", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{{ID: "today_rest", EditorSummary: "A nap was recorded.", Fresh: true}}}
	var got string
	result, err := WithDrafts(context.Background(), writer{}, ai.ProviderConfig{}, in, func(a ai.InsightAttempt, d string) { got = d })
	if err == nil || got != "Rejected example" || result.Insight != nil || result.Text != "" {
		t.Fatal("rejected draft boundary")
	}
}
