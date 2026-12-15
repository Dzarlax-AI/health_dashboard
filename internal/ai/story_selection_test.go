package ai

import (
	"context"
	"fmt"
	"health-receiver/internal/health"
	"strings"
	"sync/atomic"
	"testing"
)

type storyStub struct {
	Provider
	t                *testing.T
	order            string
	authors, reviews atomic.Int32
}

func (s *storyStub) Generate(ctx context.Context, c ProviderConfig, q GenerationRequest) (GenerationResult, error) {
	var output string
	switch q.ResponseSchema.Name {
	case "today_ai_insight_v2":
		s.authors.Add(1)
		if !strings.Contains(string(q.UserPayload), "Как пройдёт утро?") {
			s.t.Error("missing previous story")
		}
		output = fmt.Sprintf(`{"version":%q,"locale":"ru","slot":"overall","insight":{"text":"Сегодня получилось отдохнуть и днём.","fact_ids":["A"],"alternative_action":""}}`, health.AIInsightVersion)
	case "diary_order_v1":
		output = s.order
	case "today_ai_insight_review_v2":
		if strings.Contains(string(q.UserPayload), "Как пройдёт утро?") || c.MaxOutputTokens != 4096 {
			s.t.Error("review isolation")
		}
		if s.reviews.Add(1) == 1 {
			output = fmt.Sprintf(`{"version":%q,"verdict":"reject","categories":["unsupported_fact_or_number"]}`, aiInsightSafetyVersion)
		} else {
			output = fmt.Sprintf(`{"version":%q,"verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`, aiInsightSafetyVersion)
		}
	default:
		s.t.Error("unknown call")
	}
	return GenerationResult{Text: output}, nil
}
func TestStorySelection(t *testing.T) {
	in := health.AIInsightInput{Date: "2026-12-14", Version: health.AIInsightInputVersion, Locale: "ru", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{{ID: "today_rest", Domain: "sleep", Fresh: true, EditorSummary: "A nap was recorded today.", Statement: "A nap was recorded today."}}}
	history := []string{"1 дн. назад — Как пройдёт утро?"}
	p := &storyStub{t: t, order: `{"order":[3,1,2]}`}
	d, err := SelectDiaryStory(context.Background(), p, ProviderConfig{}, in, history)
	if err != nil || d[2].Status != "unsupported_fact_or_number" || d[0].Status != "ready" || d[1].Status != "unreviewed" || p.authors.Load() != 3 || p.reviews.Load() != 2 {
		t.Fatal(err, d)
	}
	p.order = `{"order":[2,2,3]}`
	if _, e := SelectDiaryStory(context.Background(), p, ProviderConfig{}, in, history); e == nil || p.reviews.Load() != 2 {
		t.Fatal("invalid ranking")
	}
	in.Facts = nil
	if _, e := SelectDiaryStory(context.Background(), p, ProviderConfig{}, in, history); e != nil || p.authors.Load() != 6 {
		t.Fatal("old story used as evidence")
	}
}
