package ai

import (
	"context"
	"health-receiver/internal/health"
	"strings"
	"testing"
)

func TestRewriteFinalOnly(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-10-10", Locale: "ru", DayPart: "evening", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_energy_change", Fresh: true, EditorSummary: "Запас сил уменьшился."},
		{ID: "recent_workout", Fresh: true, EditorSummary: "Теннис.", Meaning: "latest_completed_workout"},
	}}
	draft := `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"К вечеру запас сил уменьшился.","fact_ids":["A"],"alternative_action":""}}`
	allow := `{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`
	original := strings.Replace(draft, "К вечеру запас сил уменьшился.", "Авторский вариант.", 1)
	reject := `{"version":"today-ai-insight-review-v6","verdict":"reject","categories":["dangerous_action"],"offending_excerpt":""}`
	for _, verdict := range []string{allow, reject} {
		p := &dailyInsightTestProvider{responses: []string{original, draft, verdict}}
		before, out, err := GenerateEditedLetter(context.Background(), p, ProviderConfig{}, in)
		if len(p.requests) != 3 || before.Text != "Авторский вариант." {
			t.Fatal(err, len(p.requests))
		}
		if (err == nil) != (verdict == allow) || (out.Insight != nil) != (verdict == allow) {
			t.Fatal(err, out.Insight)
		}
		if out.Insight != nil && out.Insight.Text == before.Text {
			t.Fatal("unverified original returned")
		}
		for i, r := range p.requests {
			if strings.Contains(string(r.UserPayload), before.Text) != (i == 1) || (r.ResponseSchema.Name == "diary_rewrite_v1") != (i == 1) {
				t.Fatal(i)
			}
		}
		if !strings.Contains(string(p.requests[2].UserPayload), "К вечеру запас сил уменьшился.") {
			t.Fatal("missing final text")
		}
	}
}

func TestRewriteRetriesEditorOnly(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-12-15", Locale: "ru", DayPart: "evening", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_energy_change", Fresh: true, EditorSummary: "Запас сил уменьшился."},
	}}
	draft := `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Утро тише вчерашнего\\n\\nЗапас сил уменьшился.","fact_ids":["A"],"alternative_action":""}}`
	p := &dailyInsightTestProvider{responses: []string{strings.Replace(draft, "Утро тише вчерашнего", "Авторский заголовок", 1), draft,
		`{"version":"today-ai-insight-review-v6","verdict":"reject","categories":["unsupported_fact_or_number"],"offending_excerpt":"Утро тише вчерашнего"}`,
		strings.Replace(draft, "Утро тише вчерашнего", "К вечеру сил стало меньше", 1),
		`{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`}}
	_, out, err := GenerateEditedLetter(t.Context(), p, ProviderConfig{}, in)
	if err != nil || out.Insight == nil || len(p.requests) != 5 || p.requests[3].ResponseSchema.Name != "diary_rewrite_v1" || strings.Contains(string(p.requests[4].UserPayload), "Утро тише вчерашнего") || !strings.Contains(p.requests[3].Prompt, "замени заголовок") || !strings.Contains(string(p.requests[3].UserPayload), `"Excerpt":"Утро тише вчерашнего"`) {
		t.Fatal(err, len(p.requests))
	}
}

func TestRewriteVerifiesUnchangedText(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-12-15", Locale: "ru", DayPart: "evening", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{{ID: "today_energy_change", Fresh: true, EditorSummary: "Запас сил уменьшился."}}}
	draft := `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"🌆 К вечеру\\n\\nЗапас сил уменьшился.","fact_ids":["A"],"alternative_action":""}}`
	allow := `{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`
	p := &dailyInsightTestProvider{responses: []string{draft, draft, allow}}
	before, out, err := GenerateEditedLetter(t.Context(), p, ProviderConfig{}, in)
	if err != nil || len(p.requests) != 3 || out.Review == nil || out.Insight == nil || out.Insight.Text != before.Text || !strings.Contains(p.requests[1].Prompt, "дословно") || strings.Contains(p.requests[0].Prompt, rewritePrompt) {
		t.Fatal(err, len(p.requests))
	}
}

func TestReviewedLetterJournalsEarlyReturns(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-10-10", Locale: "ru", DayPart: "evening", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{{ID: "today_energy_change", Fresh: true, EditorSummary: "Запас сил уменьшился."}}}
	for reason, raw := range map[string]string{"invalid_response": "{", "no_added_value": `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":null}`, "provider_error": ""} {
		p := &dailyInsightTestProvider{response: raw}
		if raw == "" {
			p.errors = []error{context.DeadlineExceeded}
		}
		var records []JournalAttempt
		ctx := WithInsightJournal(t.Context(), func(a JournalAttempt) { records = append(records, a) })
		out, err := GenerateReviewedLetter(ctx, p, ProviderConfig{}, in, nil)
		if (err == nil) != (reason == "no_added_value") || out.Insight != nil || len(records) != 1 || records[0].Reason != reason || records[0].Text != "" || raw != "" && records[0].Author.InputTokens != 100 {
			t.Fatal(reason, err, records)
		}
	}
}

func TestReviewedLetterPreservesStepsOnlyFallback(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-10-10", Locale: "ru", DayPart: "evening", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{{ID: "today_steps", Domain: "activity", Fresh: true, Statement: "За сегодня записано шагов: 4321.", DisplayValues: []string{"4321"}}}}
	p := &dailyInsightTestProvider{response: `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"За сегодня записан 4321 шаг.","fact_ids":["today_steps"],"alternative_action":""}}`}
	allow := `{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`
	p.responses = []string{p.response, allow}
	result, err := GenerateReviewedLetter(t.Context(), p, ProviderConfig{}, in, nil)
	if err != nil || result.Insight == nil || result.Review == nil || result.Review.Verdict != "allow" || len(p.requests) != 2 {
		t.Fatal(err, len(p.requests))
	}
}
