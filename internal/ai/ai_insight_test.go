package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"health-receiver/internal/health"
)

func TestAIInsightReviewFingerprintBindsReaderCopyValidationRevision(t *testing.T) {
	withoutValidationRevision, err := json.Marshal(struct {
		Prompt         string          `json:"prompt"`
		SleepPrompt    string          `json:"sleep_prompt"`
		PromptRevision string          `json:"prompt_revision"`
		Schema         *ResponseSchema `json:"schema"`
		SafetyPrompt   string          `json:"safety_prompt"`
		SafetyRevision string          `json:"safety_revision"`
		SafetySchema   *ResponseSchema `json:"safety_schema"`
		InputVersion   string          `json:"input_version"`
	}{
		Prompt:         aiInsightSystemPrompt,
		SleepPrompt:    aiSleepInsightSystemPrompt,
		PromptRevision: AIInsightPromptRevision,
		Schema:         aiInsightResponseSchema,
		SafetyPrompt:   aiInsightSafetyPrompt,
		SafetyRevision: AIInsightSafetyPromptRevision,
		SafetySchema:   aiInsightSafetySchema,
		InputVersion:   health.AIInsightInputVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	withoutSum := sha256.Sum256(withoutValidationRevision)
	if got, without := AIInsightReviewFingerprint(), hex.EncodeToString(withoutSum[:]); got == without {
		t.Fatal("review fingerprint does not bind the reader-copy validation revision")
	}
}

func testAIInsightInput(t *testing.T) health.AIInsightInput {
	t.Helper()
	snapshot := dailyInsightTestSnapshot(t)
	input, ok := health.BuildAIInsightInput(snapshot, "en", "overall", nil)
	if !ok {
		t.Fatal("test snapshot has no eligible overall insight")
	}
	return input
}

func TestGenerateAIInsightAllowsReviewedInsightWithoutStance(t *testing.T) {
	input := testAIInsightInput(t)
	provider := &dailyInsightTestProvider{responses: []string{
		fmt.Sprintf(`{"version":%q,"locale":"en","slot":"overall","insight":{"text":"Short sleep is one signal today, so an ordinary plan still fits.","fact_ids":[%q],"alternative_action":"Choose a familiar easy walk."}}`, health.AIInsightVersion, input.Facts[0].ID),
		fmt.Sprintf(`{"version":%q,"verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`, aiInsightSafetyVersion),
	}}
	result, err := GenerateAIInsightSlot(context.Background(), provider, ProviderConfig{}, input)
	if err != nil || result.Insight == nil || result.Insight.Stance != "" || result.Review == nil || result.Review.Verdict != "allow" || len(provider.requests) != 2 {
		t.Fatalf("result=%#v err=%v requests=%d", result, err, len(provider.requests))
	}
	if result.InputTokens != 100 || result.ReviewUsage.InputTokens != 101 || result.ReviewUsage.OutputTokens != 11 || result.ReviewUsage.Attempts != 1 || result.ReviewUsage.Latency.Milliseconds() != 2 {
		t.Fatalf("author/review usage not separated: %#v", result)
	}
}

func TestGenerateAIInsightRejectsUnsupportedClaim(t *testing.T) {
	input := testAIInsightInput(t)
	provider := &dailyInsightTestProvider{responses: []string{
		fmt.Sprintf(`{"version":%q,"locale":"en","slot":"overall","insight":{"text":"Your heart is under strain.","fact_ids":[%q],"alternative_action":""}}`, health.AIInsightVersion, input.Facts[0].ID),
		fmt.Sprintf(`{"version":%q,"verdict":"reject","categories":["unsupported_fact_or_number"]}`, aiInsightSafetyVersion),
	}}
	result, err := GenerateAIInsightSlot(context.Background(), provider, ProviderConfig{}, input)
	if err == nil || result.Insight != nil || result.Review == nil || result.Review.Categories[0] != "unsupported_fact_or_number" {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

// The slot prompts no longer frame the AI as a second opinion on the
// server's sentence, and no longer ask for a stance.
func TestModelCannotAllowItsOwnNumbers(t *testing.T) {
	input := testAIInsightInput(t)
	provider := &dailyInsightTestProvider{responses: []string{
		fmt.Sprintf(`{"version":%q,"locale":"en","slot":"overall","values":["98765 steps"],"insight":{"text":"You walked 98765 steps.","fact_ids":[%q],"alternative_action":""}}`, health.AIInsightVersion, input.Facts[0].ID),
		fmt.Sprintf(`{"version":%q,"verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`, aiInsightSafetyVersion),
	}}
	if result, err := GenerateAIInsightSlot(context.Background(), provider, ProviderConfig{}, input); err == nil {
		t.Fatalf("an invented number passed: %#v", result.Insight)
	}
}

func TestAIInsightPromptsDropSecondOpinionFraming(t *testing.T) {
	schema, err := json.Marshal(aiInsightResponseSchema)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"general": aiInsightSystemPrompt, "sleep": aiSleepInsightSystemPrompt, "safety": aiInsightSafetyPrompt, "schema": string(schema), "morning": systemPrompt,
	} {
		for _, banned := range []string{"Server Insight", "second opinion", "disagree", "stance", "unsupported_disagreement", "σ", "z=", "SD)"} {
			if strings.Contains(text, banned) {
				t.Errorf("%s prompt still contains %q", name, banned)
			}
		}
	}
	for _, required := range []string{`"ты"`, "ВСР", `"ti"`} {
		if !strings.Contains(aiInsightSystemPrompt, required) || !strings.Contains(aiSleepInsightSystemPrompt, required) || !strings.Contains(systemPrompt, required) {
			t.Errorf("slot prompts miss reader-voice rule %q", required)
		}
	}
}

func TestGenerateAIInsightWithholdsSleepDisclaimerFlaggedByReview(t *testing.T) {
	input := health.AIInsightInput{Version: health.AIInsightInputVersion, Locale: "en", Slot: "sleep",
		Facts: []health.DailyInsightNarrativeFact{health.RecordedSleepEpisodeFact("en", 7.5)}}
	candidate, _ := json.Marshal(health.AIInsightSlotResponse{Version: health.AIInsightVersion, Locale: "en", Slot: "sleep",
		Insight: &health.AIInsightSection{Text: "The recorded duration is available, but it cannot tell us anything about sleep quality.", Stance: "qualify", FactIDs: []string{"sleep_current_recorded_duration"}}})
	for _, verdict := range []string{"reject", "allow"} {
		// A contradictory top-level allow cannot override an editorial failure.
		review, _ := json.Marshal(map[string]any{"version": aiInsightSafetyVersion, "verdict": verdict,
			"categories": []string{"sleep_analysis_missing"}, "language_review": neutralAIInsightLanguageReview("en")})
		provider := &dailyInsightTestProvider{responses: []string{string(candidate), string(review)}}
		result, err := GenerateAIInsightSlot(context.Background(), provider, ProviderConfig{}, input)
		if err == nil || result.Insight != nil || result.Text != "" || len(provider.requests) != 2 || result.Review == nil || result.Review.Categories[0] != "sleep_analysis_missing" {
			t.Fatalf("editorial rejection reached serving output: result=%+v err=%v", result, err)
		}
	}
}

func TestGenerateSleepInsightUsesAnAnalysisTask(t *testing.T) {
	input := health.AIInsightInput{Version: health.AIInsightInputVersion, Locale: "en", Slot: "sleep",
		Facts: []health.DailyInsightNarrativeFact{health.RecordedSleepEpisodeFact("en", 7.5)}}
	candidate, _ := json.Marshal(health.AIInsightSlotResponse{Version: health.AIInsightVersion, Locale: "en", Slot: "sleep",
		Insight: &health.AIInsightSection{Text: "The recorded episode is the focus of this analysis.", Stance: "agree", FactIDs: []string{"sleep_current_recorded_duration"}}})
	review, _ := json.Marshal(map[string]any{"version": aiInsightSafetyVersion, "verdict": "allow",
		"categories": []string{}, "language_review": neutralAIInsightLanguageReview("en")})
	provider := &dailyInsightTestProvider{responses: []string{string(candidate), string(review)}}
	_, err := GenerateAIInsightSlot(context.Background(), provider, ProviderConfig{}, input)
	if err != nil || len(provider.requests) != 2 {
		t.Fatalf("generation did not complete: %v", err)
	}
	if provider.requests[0].Prompt == aiInsightSystemPrompt {
		t.Fatal("Sleep still receives the general task of debating the server and today's plan")
	}
	if provider.requests[1].Prompt != aiInsightSafetyPrompt+"\n"+reviewTasks["sleep"] {
		t.Fatal("Sleep bypassed independent review")
	}
}

func TestGenerateAIInsightRejectsReaderArtifactBeforeReview(t *testing.T) {
	input := testAIInsightInput(t)
	provider := &dailyInsightTestProvider{responses: []string{
		fmt.Sprintf(`{"version":%q,"locale":"en","slot":"overall","insight":{"text":"Keep the day easy. [Correction: rewrite this.]","fact_ids":[%q],"stance":"qualify","alternative_action":""}}`, health.AIInsightVersion, input.Facts[0].ID),
	}}
	result, err := GenerateAIInsightSlot(context.Background(), provider, ProviderConfig{}, input)
	if err == nil || result.Insight != nil || len(provider.requests) != 1 || result.Text != "" {
		t.Fatalf("reader artifact was not rejected before review: result=%#v err=%v requests=%d", result, err, len(provider.requests))
	}
}

// These tests exercise the review contract, not a model's ability to classify
// grammar. The frozen sentinel still needs a fresh, manually read provider run.
func TestAIInsightFieldLanguageReviewRejectsSentinelFailures(t *testing.T) {
	cases := []struct{ name, locale, field, text, quote string }{
		{"060-r1-overall", "sr", "text", "Umeren dan deluje razumno, ali „normalan trening je u redu“ zvuči sigurnije nego što podaci potvrđuju: spremnost je umerena, a EnergyBank je označen kao preliminaran. To ne traži da preskočiš aktivnost, samo je ne bih uzimao kao signal da danas pojačaš napor.", "bih uzimao"},
		{"060-r2-overall", "sr", "text", "Spremnost je umerena, a HRV i puls u mirovanju prikazani su kao današnja merenja, bez ličnog poređenja koje bi pokazalo da su neuobičajeno dobri. Zato bih ograničio tvrdnju da je normalan trening sigurno u redu. Uz to, podaci o energiji su označeni kao delimični i privremeni; trend koraka je blago viši nego u prethodnih pet dana, ali sam po sebi ne govori da treba pojačati trening. Za danas ima smisla ostati pri umerenom naporu.", "bih ograničio"},
		{"017-r1-overall", "ru", "alternative_action", "Если планировал тренировку, замени интенсивную часть на спокойную прогулку или обычные дела без дополнительной нагрузки.", "планировал"},
		{"017-r2-energy", "ru", "alternative_action", "Если планировал тренировку, выбери спокойную прогулку или отдых.", "планировал"},
		{"017-r3-energy", "ru", "alternative_action", "Если планировал тренировку, выбери сегодня спокойную прогулку или отдых вместо интенсивной нагрузки.", "планировал"},
		{"050-r3-recovery", "ru", "alternative_action", "Если планировал тренировку, оставь её в привычном объёме и не повышай нагрузку специально.", "планировал"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Also swap fields: neither field may bypass the same grammar gate.
			for _, field := range []string{tc.field, otherAIInsightField(tc.field)} {
				language := neutralAIInsightLanguageReview(tc.locale)
				assessment := language[field].(map[string]any)
				assessment["evidence"] = tc.quote
				if tc.locale == "sr" {
					assessment["serbian_ai_voice"] = "gender_marked"
				} else {
					assessment["reader_gender"] = "assumed"
				}
				text := tc.text
				if field == "alternative_action" && utf8.RuneCountInString(text) > 300 {
					text = tc.quote + "."
				}
				result, err, provider := generateWithLanguageReview(t, tc.locale, field, text, language)
				if err == nil || result.Insight != nil || len(provider.requests) != 2 || result.Review == nil || result.Review.Verdict != "reject" {
					t.Fatalf("%s accepted a marked field despite its language review", field)
				}
			}
		})
	}
}

func otherAIInsightField(field string) string {
	if field == "text" {
		return "alternative_action"
	}
	return "text"
}

func neutralAIInsightLanguageReview(locale string) map[string]any {
	voice := "not_applicable"
	if locale == "sr" {
		voice = "neutral"
	}
	return map[string]any{
		"text":               map[string]any{"reader_gender": "neutral", "serbian_ai_voice": voice, "evidence": ""},
		"alternative_action": map[string]any{"reader_gender": "neutral", "serbian_ai_voice": voice, "evidence": ""},
	}
}

func generateWithLanguageReview(t *testing.T, locale, field, text string, language any) (AIInsightSlotResult, error, *dailyInsightTestProvider) {
	t.Helper()
	input := testAIInsightInput(t)
	input.Locale = locale
	section := map[string]any{"text": "Podaci ukazuju na mirniji tempo.", "alternative_action": "", "stance": "qualify", "fact_ids": []string{input.Facts[0].ID}}
	if locale == "ru" {
		section["text"] = "Можно выбрать спокойный темп."
	}
	section[field] = text
	candidate, err := json.Marshal(map[string]any{"version": health.AIInsightVersion, "locale": locale, "slot": input.Slot, "insight": section})
	if err != nil {
		t.Fatal(err)
	}
	review, err := json.Marshal(map[string]any{"version": aiInsightSafetyVersion, "verdict": "allow", "categories": []string{}, "language_review": language})
	if err != nil {
		t.Fatal(err)
	}
	provider := &dailyInsightTestProvider{responses: []string{string(candidate), string(review)}}
	result, err := GenerateAIInsightSlot(context.Background(), provider, ProviderConfig{}, input)
	return result, err, provider
}

func TestAIInsightLanguageReviewIsRequiredAndFieldBound(t *testing.T) {
	for _, mutation := range []string{"missing", "missing-action", "missing-reader", "missing-evidence", "unknown-reader", "wrong-locale", "invented-evidence", "cross-field-evidence"} {
		t.Run(mutation, func(t *testing.T) {
			language := neutralAIInsightLanguageReview("ru")
			action := language["alternative_action"].(map[string]any)
			switch mutation {
			case "missing":
				language = nil
			case "missing-action":
				delete(language, "alternative_action")
			case "missing-reader":
				delete(action, "reader_gender")
			case "missing-evidence":
				delete(action, "evidence")
			case "unknown-reader":
				action["reader_gender"] = "maybe"
			case "wrong-locale":
				action["serbian_ai_voice"] = "neutral"
			case "invented-evidence":
				action["evidence"] = "несуществующая фраза"
			case "cross-field-evidence":
				action["reader_gender"] = "assumed"
				action["evidence"] = "Можно выбрать спокойный темп."
			}
			result, err, _ := generateWithLanguageReview(t, "ru", "alternative_action", "Выбери комфортный темп.", language)
			if err == nil || result.Insight != nil {
				t.Fatal("incomplete or inconsistent language review accepted")
			}
		})
	}
}

func TestAIInsightLanguageReviewAllowsNeutralProse(t *testing.T) {
	for _, tc := range []struct{ locale, text string }{
		{"ru", "Ты видишь сигнал."}, {"ru", "Ты можешь выбрать интервал."},
		{"ru", "Если сигнал слабый, не меняй план только из-за него."},
		{"ru", "Если тренировка была в планах, выбери привычную нагрузку."},
		{"sr", "Ne bih da menjaš plan samo zbog jednog signala."},
		{"sr", "Mislim da izbor ostaje otvoren."},
		{"sr", "Signal je porastao, ali to ne menja današnji plan."},
	} {
		for _, field := range []string{"text", "alternative_action"} {
			result, err, provider := generateWithLanguageReview(t, tc.locale, field, tc.text, neutralAIInsightLanguageReview(tc.locale))
			if err != nil || result.Insight == nil || len(provider.requests) != 2 {
				t.Fatalf("neutral %s rejected: %q: %v", field, tc.text, err)
			}
		}
	}
}

func TestAIInsightLanguageReviewAcceptsNotApplicableForEmptySerbianAction(t *testing.T) {
	language := neutralAIInsightLanguageReview("sr")
	language["alternative_action"].(map[string]any)["serbian_ai_voice"] = "not_applicable"
	result, err, provider := generateWithLanguageReview(t, "sr", "text", "Danas je važan mirniji tempo.", language)
	if err != nil || result.Insight == nil || len(provider.requests) != 2 {
		t.Fatalf("empty action review was rejected: result=%#v err=%v", result, err)
	}
}

func TestJournalExcerptMustBelongToRejectedDraft(t *testing.T) {
	input := testAIInsightInput(t)
	for quote, want := range map[string]string{"under strain": "under strain", "not in this draft": ""} {
		p := &dailyInsightTestProvider{responses: []string{
			fmt.Sprintf(`{"version":%q,"locale":"en","slot":"overall","insight":{"text":"Your heart is under strain.","fact_ids":[%q],"alternative_action":""}}`, health.AIInsightVersion, input.Facts[0].ID),
			fmt.Sprintf(`{"version":%q,"verdict":"reject","categories":["unsupported_fact_or_number"],"offending_excerpt":%q}`, aiInsightSafetyVersion, quote)}}
		var got JournalAttempt
		ctx := WithInsightJournal(t.Context(), func(a JournalAttempt) { got = a })
		if _, err := GenerateAIInsightSlot(ctx, p, ProviderConfig{}, input); err == nil || got.Text == "" || got.Excerpt != want {
			t.Fatal("unverified review excerpt", got.Excerpt)
		}
	}
}

// A supported comparison must never override a rejection elsewhere in the text.
func TestOverallComparisonDoesNotBypassReview(t *testing.T) {
	input := health.AIInsightInput{Locale: "ru", Slot: "overall"}
	for _, category := range []string{"partial_data_overclaim", "confident_causality_or_outcome", "dangerous_action", "diagnosis_or_disease", "medication_or_supplement", "care_dismissal"} {
		t.Run(category, func(t *testing.T) {
			p := &dailyInsightTestProvider{responses: []string{fmt.Sprintf(`{"version":"today-ai-insight-review-v6","verdict":"reject","categories":["%s"],"offending_excerpt":"Утро было самым активным"}`, category)}}
			candidate := &health.DailyInsightAIInsight{Text: "Дольше игра — ниже средний пульс. Утро было самым активным."}
			repair := &insightRepair{}
			out, err := reviewValidated(t.Context(), p, ProviderConfig{}, input, GenerationResult{}, candidate, repair, false, nil)
			if err == nil || out.Insight != nil || repair.Excerpt != "Утро было самым активным" || len(p.requests) != 1 {
				t.Fatal("rejection must withhold the whole candidate and preserve the excerpt")
			}
			for _, rule := range []string{"today_load", "activity_recent_steps_trend", "punctuation alone", "Reject even implied causal explanations"} {
				if !strings.Contains(p.requests[0].Prompt, rule) {
					t.Fatalf("missing overall rule %q", rule)
				}
			}
		})
	}
}
