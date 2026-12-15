// Package insightprobe is for explicitly authorized, private diagnostic runs.
// It never persists drafts or exposes them through the production observer.
package insightprobe

import (
	"context"
	"encoding/json"

	"health-receiver/internal/ai"
	"health-receiver/internal/health"
)

type capture struct {
	ai.Provider
	text string
}

func (p *capture) Generate(ctx context.Context, cfg ai.ProviderConfig, req ai.GenerationRequest) (ai.GenerationResult, error) {
	result, err := p.Provider.Generate(ctx, cfg, req)
	if req.ResponseSchema != nil && req.ResponseSchema.Name == "today_ai_insight_v2" {
		p.text = ""
		var candidate health.AIInsightSlotResponse
		if err == nil && json.Unmarshal([]byte(result.Text), &candidate) == nil && candidate.Insight != nil && ai.RejectSensitiveMetrics([]byte(candidate.Insight.Text)) == nil {
			p.text = candidate.Insight.Text
		}
	}
	return result, err
}

// WithDrafts reports only the writer's message and the normal attempt outcome,
// including locally rejected attempts. Never return raw JSON or review content.
func WithDrafts(ctx context.Context, provider ai.Provider, cfg ai.ProviderConfig, input health.AIInsightInput, receive func(ai.InsightAttempt, string)) (ai.AIInsightSlotResult, error) {
	p := &capture{Provider: provider}
	return ai.GenerateDiaryInsight(ctx, p, cfg, input, func(a ai.InsightAttempt) {
		draft := p.text
		p.text = ""
		receive(a, draft)
	})
}
