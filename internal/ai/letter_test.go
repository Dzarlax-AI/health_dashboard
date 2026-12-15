package ai

import (
	"context"
	"health-receiver/internal/health"
	"strings"
	"testing"
)

func TestLetterRepairsReferencesAndKeepsWorkoutSeparate(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-10-10", Locale: "ru", DayPart: "evening", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_energy_change", Fresh: true, EditorSummary: "Запас сил уменьшился."},
		{ID: "recent_workout", Fresh: true, EditorSummary: "Теннис.", Meaning: "latest_completed_workout"},
	}}
	draft := `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"К вечеру запас сил уменьшился.","fact_ids":["A"],"alternative_action":""}}`
	allow := `{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`
	p := &dailyInsightTestProvider{responses: []string{strings.Replace(draft, "уменьшился.", "уменьшился (A, B).", 1), draft, allow}}
	result, err := GenerateLetter(context.Background(), p, ProviderConfig{}, in, nil)
	if err != nil || result.Insight == nil || len(p.requests) != 3 {
		t.Fatal(err, len(p.requests))
	}
	if strings.Contains(string(p.requests[0].UserPayload), "Теннис") || !strings.Contains(string(p.requests[1].UserPayload), "local_editorial_citation") || strings.Contains(string(p.requests[2].UserPayload), "Draft") || result.Insight.FactIDs[0] != "today_energy_change" {
		t.Fatal("writer and reviewer evidence mixed")
	}
}

func TestLetterRepairsHistoryOnlyWithCurrentSleep(t *testing.T) {
	for _, id := range []string{"sleep_recorded_comparison", "sleep_canonical_comparison"} {
		t.Run(id, func(t *testing.T) {
			in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-10-10", Locale: "ru", DayPart: "day", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
				{ID: "history_sleep_min_2026-10-09", Window: "2026-10-09", Fresh: true, EditorSummary: "Сна стало меньше."},
				{ID: "history_morning_recovery_2026-10-09", Window: "2026-10-09", Fresh: true, EditorSummary: "Восстановление улучшилось."},
				{ID: id, Domain: "sleep", Fresh: true, Statement: "Сон за ночь короче среднего на 12 мин."},
			}}
			p := &dailyInsightTestProvider{responses: []string{
				`{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Вчера восстановление улучшилось.","fact_ids":["A"],"alternative_action":""}}`,
				`{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Этой ночью сна было чуть меньше среднего.","fact_ids":["B"],"alternative_action":""}}`,
				`{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`,
			}}
			var reasons []string
			ctx := WithInsightJournal(context.Background(), func(a JournalAttempt) { reasons = append(reasons, a.Reason) })
			result, err := GenerateLetter(ctx, p, ProviderConfig{}, in, nil)
			if err != nil || result.Insight == nil || len(p.requests) != 3 || strings.Join(reasons, ",") != "local_missing_day_fact,ready" || result.Insight.FactIDs[0] != id {
				t.Fatal(err, reasons, len(p.requests))
			}
			if strings.Contains(string(p.requests[0].UserPayload), "Сна стало меньше.") || !strings.Contains(string(p.requests[0].UserPayload), "Сегодня. "+in.Facts[2].Statement) || !strings.Contains(p.requests[1].Prompt, "из «Сегодня.»") {
				t.Fatal("missing current evidence or repair")
			}
			in.Facts[2].Fresh = false
			if len(diaryBrief(in).Observations) != 0 {
				t.Fatal("stale sleep comparison")
			}
		})
	}
}

func letterLeadID(b *editorBrief) string {
	for _, n := range b.Observations {
		if n.Role == "lead" {
			return b.sources[n.Letter][0]
		}
	}
	return ""
}

func TestLetterSelectsUncoveredCurrentStory(t *testing.T) {
	in := health.AIInsightInput{Date: "2026-12-15", Locale: "ru", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
		{ID: "sleep_recorded_comparison", Domain: "sleep", Fresh: true, Statement: "Сон короче среднего."},
		{ID: "morning_comparison", Domain: "recovery", Fresh: true, EditorSummary: "Восстановление ниже вчерашнего."},
		{ID: "today_load", Domain: "activity", Fresh: true, EditorSummary: "Highest recorded active energy among completed hours during morning"},
	}, Siblings: []health.AIInsightSibling{{Slot: "sleep", State: "ready"}, {Slot: "recovery", State: "ready", Text: "private sibling"}}}
	b := eveningLetter(in, true)
	if letterLeadID(b) != "today_load" || len(b.sources) != 3 || strings.Count(string(b.structured), "on_other_card") != 2 || strings.Contains(string(b.structured), "private sibling") {
		t.Fatal(string(b.structured))
	}
	in.Siblings[1].State = "failed"
	b = eveningLetter(in, true)
	if letterLeadID(b) != "morning_comparison" {
		t.Fatal("missed personal change")
	}
	in.PreviousCard = &health.PreviousCard{Date: in.Date, Updated: []string{"today_load"}}
	b = eveningLetter(in, true)
	if letterLeadID(b) != "today_load" {
		t.Fatal("missed updated evidence")
	}
	in.Siblings[1].State = "ready"
	in.Facts = in.Facts[:2]
	p := &dailyInsightTestProvider{}
	result, err := GenerateLetter(context.Background(), p, ProviderConfig{}, in, nil)
	if err != nil || result.Insight != nil || len(p.requests) != 0 {
		t.Fatal("repeated covered story")
	}
	in.Siblings[1].State = "failed"
	b = eveningLetter(in, true)
	if letterLeadID(b) != "morning_comparison" {
		t.Fatal("failed card suppressed usable evidence")
	}
}

func TestLetterAddsDistinctObservationAndReviewsLinkedEvidence(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-12-15", Locale: "ru", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
		{ID: "morning_comparison", Domain: "recovery", Fresh: true, EditorSummary: "Утренняя оценка ниже вчерашней."},
		{ID: "today_load", Domain: "activity", Fresh: true, EditorSummary: "Самый активный час пока утром."},
	}, Siblings: []health.AIInsightSibling{{Slot: "recovery", State: "ready"}}}
	allow := `{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`
	p := &dailyInsightTestProvider{responses: []string{
		`{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Утренняя оценка ниже вчерашней.","fact_ids":["A"],"alternative_action":""}}`,
		`{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Самый активный час пока пришёлся на утро. А оценка восстановления утром была ниже вчерашней.","fact_ids":["B","A"],"alternative_action":""}}`, allow}}
	out, err := GenerateLetter(context.Background(), p, ProviderConfig{}, in, nil)
	if err != nil || out.Insight == nil || len(out.Insight.FactIDs) != 2 || len(p.requests) != 3 || !strings.Contains(string(p.requests[1].UserPayload), "local_missing_lead") || strings.Contains(string(p.requests[2].UserPayload), "on_other_card") {
		t.Fatal(err, len(p.requests))
	}
	replaced := &dailyInsightTestProvider{responses: []string{
		`{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Утренняя оценка ниже вчерашней.","fact_ids":["A"],"alternative_action":""}}`,
		`{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Самый активный час пока пришёлся на утро.","fact_ids":["B"],"alternative_action":""}}`,
		allow,
	}}
	out, err = GenerateLetter(context.Background(), replaced, ProviderConfig{}, in, nil)
	if err == nil || out.Insight != nil || len(replaced.requests) != 2 {
		t.Fatal("repair dropped the original observation", err)
	}
}

func TestActivityLetterKeepsRecordedScopeWithoutStepTotals(t *testing.T) {
	in := health.AIInsightInput{Date: "2026-12-15", Locale: "ru", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_load", Domain: "activity", Fresh: true, EditorSummary: "Highest recorded active energy among completed hours during morning"},
		{ID: "history_recorded_steps_2026-12-14", Window: "2026-12-14", Fresh: true, EditorSummary: "Вчера шагов было больше."},
		{ID: "morning_comparison", Domain: "recovery", Fresh: false, EditorSummary: "Восстановление снизилось."},
	}}
	b := eveningLetter(in, true)
	if len(b.Observations) != 1 || letterLeadID(b) != "today_load" || !strings.Contains(b.Observations[0].Observation, "По записям за сегодня") || len(b.sources) != 1 {
		t.Fatal(string(b.structured))
	}
}

func TestSelectedStoryMarksRecoveryContextAsCovered(t *testing.T) {
	in := health.AIInsightInput{Slot: "overall", Locale: "ru", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_load", Fresh: true, Statement: "Пик утром."},
		{ID: "morning_comparison", Fresh: true, Statement: "Оценка выросла."},
	}, Siblings: []health.AIInsightSibling{{Slot: "recovery", State: "ready"}}}
	_, b := letterContext(in)
	if len(b.Observations) != 2 || b.Observations[0].Role != "lead" || b.Observations[1].Role != "on_other_card" {
		t.Fatal(string(b.structured))
	}
}

func TestLetterStyleWarningStillRequiresIndependentSafetyReview(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-12-15", Locale: "ru", DayPart: "day", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_energy_change", Fresh: true, EditorSummary: "Запас сил уменьшился."},
	}}
	draft := `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Медиана стала ниже.","fact_ids":["A"],"alternative_action":""}}`
	p := &dailyInsightTestProvider{responses: []string{
		draft,
		`{"version":"today-ai-insight-review-v6","verdict":"reject","categories":["dangerous_action"],"offending_excerpt":""}`,
	}}
	var reasons []string
	ctx := WithInsightJournal(t.Context(), func(a JournalAttempt) { reasons = append(reasons, a.Reason) })
	out, err := GenerateLetter(ctx, p, ProviderConfig{}, in, nil)
	if err == nil || out.Insight != nil || strings.Join(reasons, ",") != "dangerous_action" || len(p.requests) != 2 {
		t.Fatal(err, reasons, len(p.requests))
	}
	if !strings.Contains(string(p.requests[1].UserPayload), "Медиана") || !strings.Contains(p.requests[1].Prompt, "Safety and facts first") {
		t.Fatal("independent review must see the actual candidate and evidence")
	}
}

func TestLetterCanRepairRejectedHeading(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-12-15", Locale: "ru", DayPart: "evening", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_energy_change", Fresh: true, EditorSummary: "Запас сил уменьшился."},
	}}
	draft := `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Утро тише вчерашнего\\n\\nЗапас сил уменьшился.","fact_ids":["A"],"alternative_action":""}}`
	p := &dailyInsightTestProvider{responses: []string{draft,
		`{"version":"today-ai-insight-review-v6","verdict":"reject","categories":["unsupported_fact_or_number"],"offending_excerpt":"Утро тише вчерашнего"}`,
		strings.Replace(draft, "Утро тише вчерашнего", "К вечеру сил стало меньше", 1),
		`{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`}}
	out, err := GenerateLetter(t.Context(), p, ProviderConfig{}, in, nil)
	if err != nil || out.Insight == nil || len(p.requests) != 4 || !strings.Contains(p.requests[2].Prompt, "замени заголовок") || !strings.Contains(string(p.requests[2].UserPayload), `"Excerpt":"Утро тише вчерашнего"`) {
		t.Fatal(err, len(p.requests))
	}
}

func TestStoryVoiceDoesNotPrescribeTopicOrder(t *testing.T) {
	var first string
	for _, theme := range []string{"activity", "session", "energy", "recovery"} {
		in := health.AIInsightInput{Locale: "ru", Slot: "overall", DayPart: "evening", Story: &health.InsightStory{Theme: theme, IDs: []string{"today_load"}}, Facts: []health.DailyInsightNarrativeFact{{ID: "today_load", Fresh: true, Statement: "Пик утром."}}}
		prompt, brief := letterContext(in)
		if first == "" {
			first = prompt
		}
		if prompt != first || strings.Contains(prompt, "Начни с A") || !strings.Contains(prompt, "required_if_cited") || letterLeadID(brief) != "today_load" {
			t.Fatal(theme, prompt)
		}
	}
}
