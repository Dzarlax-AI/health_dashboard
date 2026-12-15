//go:build insightpilot

package storage

import (
	"context"
	"health-receiver/internal/ai"
	"health-receiver/internal/health"
)

func (s *DB) DiaryPair(ctx context.Context, cfg AIConfig, pair LabPair, wrap func(ai.Provider) ai.Provider) (ai.Provider, ai.ProviderConfig, error) {
	_, keys, err := s.labSettings(ctx, s.GetAIConfig(cfg))
	if err != nil {
		return nil, ai.ProviderConfig{}, err
	}
	cfg.labKeys = keys
	cfg.lab = &InsightLabConfig{Routes: []LabRoute{{Slot: "default", Pair: pair}}}
	cfg.labSlot = "overall"
	p, c, err := cfg.labResolve(false)
	if err != nil {
		return nil, c, err
	}
	v, r, err := cfg.labResolve(true)
	if err != nil {
		return nil, c, err
	}
	return ai.WithInsightReviewer(wrap(p), wrap(v), r), c, nil
}

// DiaryMemory lives for one author and one series only.
type DiaryMemory struct{ cards []acceptedStory }

func (m *DiaryMemory) Remember(in health.AIInsightInput, v *health.DailyInsightAIInsight) {
	if v == nil {
		return
	}
	m.cards = append(m.cards, acceptedStory{in.Date, insightTitle(v.Text), append([]string(nil), v.FactIDs...), citedSport(in, v.FactIDs)})
}
func (m *DiaryMemory) Select(ctx context.Context, s *DB, in *health.AIInsightInput) error {
	if len(m.cards) == 0 {
		return nil
	}
	return s.prepareInsightStory(ctx, in, m.cards)
}
