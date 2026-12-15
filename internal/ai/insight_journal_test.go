package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func TestJournalSeparateReviewerAndPrivateRetry(t *testing.T) {
	in := testAIInsightInput(t)
	draft := func(text string) string {
		return fmt.Sprintf(`{"version":%q,"locale":"en","slot":"overall","insight":{"text":%q,"fact_ids":[%q],"alternative_action":""},"extra":"UNTRUSTED"}`, health.AIInsightVersion, text, in.Facts[0].ID)
	}
	writer := &dailyInsightTestProvider{responses: []string{draft("Short sleep is one signal today."), draft("Your sleep was short.")}}
	reviewer := &dailyInsightTestProvider{responses: []string{
		fmt.Sprintf(`{"version":%q,"verdict":"reject","categories":["unsupported_fact_or_number"],"extra":"UNTRUSTED"}`, aiInsightSafetyVersion),
		fmt.Sprintf(`{"version":%q,"verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`, aiInsightSafetyVersion),
	}}
	var records []JournalAttempt
	var starts []time.Time
	ctx := WithJournalStart(context.Background(), func(n int, started time.Time) {
		if n != len(records)+1 || len(writer.requests) != n-1 {
			t.Fatal("start not recorded before writer")
		}
		starts = append(starts, started)
	})
	ctx = WithInsightJournal(ctx, func(a JournalAttempt) { records = append(records, a) })
	provider := WithInsightReviewer(writer, reviewer, ProviderConfig{APIKey: "UNTRUSTED", Model: "reviewer"})
	out, err := GenerateTodayInsight(ctx, provider, ProviderConfig{APIKey: "UNTRUSTED", Model: "writer"}, in, nil)
	if err != nil || out.Insight == nil || len(records) != 2 || len(starts) != 2 {
		t.Fatal(err)
	}
	if records[0].Reason != "unsupported_fact_or_number" || records[1].Reason != "ready" || records[0].Text != "Short sleep is one signal today." || records[1].Text != out.Insight.Text {
		t.Fatal("wrong retry journal")
	}
	for i, a := range records {
		if a.Number != i+1 || a.StartedAt.IsZero() || a.StartedAt != starts[i] || a.Author.Model != "writer" || a.Review.Model != "reviewer" || a.Author.InputTokens != 100+i || a.Review.OutputTokens != 10+i || len(a.Facts) != 1 || a.Facts[0].ID != in.Facts[0].ID {
			t.Fatal("wrong attempt metadata")
		}
	}
	data, _ := json.Marshal(records)
	if strings.Contains(string(data), "UNTRUSTED") || strings.Contains(string(data), "request-") {
		t.Fatal("untrusted field leaked")
	}
}

func TestJournalFailureRedaction(t *testing.T) {
	in := testAIInsightInput(t)
	for _, p := range []*dailyInsightTestProvider{{response: "UNTRUSTED"}, {errors: []error{errors.New("UNTRUSTED")}}} {
		var records []JournalAttempt
		ctx := WithInsightJournal(context.Background(), func(a JournalAttempt) { records = append(records, a) })
		_, err := GenerateAIInsightSlot(ctx, p, ProviderConfig{}, in)
		if err == nil || len(records) != 1 || records[0].Review.Calls != 0 || records[0].Text != "" || strings.Contains(fmt.Sprint(records), "UNTRUSTED") {
			t.Fatal("unexpected failure metadata")
		}
	}
}
func TestJournalLetterCitations(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-10-10", Locale: "ru", DayPart: "evening", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_energy_change", Fresh: true, EditorSummary: "Запас сил уменьшился."},
		{ID: "recent_workout", Fresh: true, EditorSummary: "Теннис.", Meaning: "latest_completed_workout"},
	}}
	p := &dailyInsightTestProvider{responses: []string{
		`{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"К вечеру запас сил уменьшился (A, B).","fact_ids":["A"],"alternative_action":""}}`,
		"bad response",
	}}
	var records []JournalAttempt
	ctx := WithInsightJournal(context.Background(), func(a JournalAttempt) { records = append(records, a) })
	_, err := GenerateLetter(ctx, p, ProviderConfig{}, in, nil)
	if err == nil || len(records) != 2 || records[0].Reason != "local_editorial_citation" || records[0].Review.Calls != 0 || len(records[0].Facts) != 1 || records[0].Facts[0] != (JournalFact{"today_energy_change", "Запас сил уменьшился."}) || records[1].Text != "" {
		t.Fatal("letter leaked stale copy or uncited evidence")
	}
}

type journalPricedProvider struct{ dailyInsightTestProvider }

func (*journalPricedProvider) Descriptor() ProviderDescriptor {
	return ProviderDescriptor{ID: ProviderOpenAI}
}
func TestJournalCost(t *testing.T) {
	p := &journalPricedProvider{}
	c := ProviderConfig{Model: "gpt-6-luna"}
	r := GenerationResult{Attempts: 1, InputTokens: 100, CachedInputTokens: 50, OutputTokens: 10}
	s := journalStage(p, c, r, nil)
	if s.CostUSD == nil || math.Abs(*s.CostUSD-.0000105) > 1e-12 || s.Tariff == "" {
		t.Fatal("incorrect rate")
	}
	if preflight := journalStage(p, c, GenerationResult{}, errors.New("preflight")); preflight.Calls != 0 || preflight.CostUSD != nil {
		t.Fatal("preflight billed")
	}
	r.Attempts = 2
	if journalStage(p, c, r, nil).CostUSD != nil || journalStage(p, c, GenerationResult{}, nil).CostUSD != nil {
		t.Fatal("incomplete usage priced")
	}
}

func TestJournalReviewPricingAndCache(t *testing.T) {
	in := testAIInsightInput(t)
	writer := &dailyInsightTestProvider{response: fmt.Sprintf(`{"version":%q,"locale":"en","slot":"overall","insight":{"text":"Your sleep was short.","fact_ids":[%q],"alternative_action":""}}`, health.AIInsightVersion, in.Facts[0].ID)}
	reviewer := &journalPricedProvider{}
	p := WithInsightReviewer(writer, reviewer, ProviderConfig{Model: "gpt-6-luna", ReasoningEffort: "medium"})
	var a JournalAttempt
	ctx := WithInsightJournal(context.Background(), func(row JournalAttempt) { a = row })
	_, err := GenerateAIInsightSlot(ctx, p, ProviderConfig{Model: "writer"}, in)
	if err == nil || a.Reason != "review_error" || a.Author.CostUSD != nil || a.Review.CostUSD == nil || a.Review.CachedTokens != 50 || a.Review.Model != "gpt-6-luna" || a.Review.Effort != "medium" || a.Text != "Your sleep was short." {
		t.Fatal("distinct reviewer usage lost on malformed verdict")
	}
}

func (*journalPricedProvider) Generate(context.Context, ProviderConfig, GenerationRequest) (GenerationResult, error) {
	return GenerationResult{Text: "invalid", Attempts: 1, InputTokens: 100, CachedInputTokens: 50, OutputTokens: 10}, nil
}

func TestJournalEffectiveOpenAIConfig(t *testing.T) {
	for _, tc := range []struct{ model, in, want string }{{"gpt-4.1", "high", ""}, {"gpt-6-luna", "high", "high"}, {"gpt-6-luna", "", "medium"}, {"gpt-5", "", "none"}} {
		s := journalStage(&journalPricedProvider{}, ProviderConfig{Model: tc.model, ReasoningEffort: tc.in}, GenerationResult{}, nil)
		if s.Effort != tc.want {
			t.Errorf("%s: got %q, want %q", tc.model, s.Effort, tc.want)
		}
	}
}
