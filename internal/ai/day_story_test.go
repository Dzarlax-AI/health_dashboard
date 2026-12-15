package ai

import (
	"context"
	"strings"
	"testing"

	"health-receiver/internal/health"
)

func TestExtendDayLetterPreservesSparseCitations(t *testing.T) {
	b := &editorBrief{
		Observations: []editorNote{{Letter: "B", Role: "lead", Observation: "Сегодня."}},
		sources:      map[string][]string{"B": {"today_load"}},
	}
	in := health.AIInsightInput{Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_load", Statement: "Сегодня.", Fresh: true},
		{ID: "today_steps", Statement: "Шаги.", Fresh: true},
	}}
	extendDayLetter(in, b)
	if len(b.Observations) != 2 || len(b.sources) != 2 || b.sources["B"][0] != "today_load" || b.sources[b.Observations[1].Letter][0] != "today_steps" {
		t.Fatal(b.sources)
	}
}

func TestEnergyWithoutDayPartChecksReserveTime(t *testing.T) {
	in := health.AIInsightInput{Slot: "energy", Facts: []health.DailyInsightNarrativeFact{{ID: "energy_authoritative_state", Fresh: true}}}
	if timingMismatch(in, "И утром ещё оставалось больше половины запаса сил.") == "" || timingMismatch(in, "Сейчас осталось больше половины утреннего запаса сил.") != "" {
		t.Fatal("wrong reserve time on a reusable card")
	}
}

func TestDayStorySelectionUsesRecordedEvidence(t *testing.T) {
	in := health.AIInsightInput{Locale: "ru", Slot: "overall", Date: "2026-11-01", DayPart: "evening", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_steps", Fresh: true, Statement: "Шаги за сегодня.", DisplayValues: []string{"7100"}},
		{ID: "activity_recent_steps_trend", Fresh: true, Statement: "Средние.", DisplayValues: []string{"5100", "6100"}},
		{ID: "sleep_recent_four_day_pattern", Fresh: true, Statement: "Две последние ночи и две предыдущие."},
		{ID: "morning_comparison", Fresh: true, Statement: "Сегодня выше вчерашней."},
	}}
	assertLead := func(id string) {
		t.Helper()
		_, b := letterContext(in)
		if got := letterLeadID(b); got != id {
			t.Fatalf("lead %q want %q", got, id)
		}
	}
	assertLead("today_steps")
	in.RecentTopics = [][]string{{"today_steps"}}
	assertLead("sleep_recent_four_day_pattern")
	in.RecentTopics = nil
	in.PreviousHeadlines = []string{"Теннис", "Сколько шагов набралось к вечеру?"}
	assertLead("sleep_recent_four_day_pattern")
	in.PreviousHeadlines = nil
	for _, n := range []string{"-1", "0", "5000", "5900", "invalid"} {
		in.Facts[0].DisplayValues[0] = n
		assertLead("sleep_recent_four_day_pattern")
	}
	in.Facts[0].DisplayValues[0] = "7100"
	in.Facts[1].Fresh = false
	assertLead("sleep_recent_four_day_pattern")
	in.Facts[1].Fresh = true
	in.DayPart = "morning"
	assertLead("sleep_recent_four_day_pattern")
}
func TestSparseStoryCannotPromoteMissingSignals(t *testing.T) {
	in := health.AIInsightInput{Locale: "ru", Slot: "overall", Date: "2026-12-01", DayPart: "evening", DomainStates: []health.AIInsightDomainState{{Domain: "energy", DataState: "partial"}}, Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_load", Fresh: true, Statement: "Пик активности утром."},
		{ID: "energy_authoritative_state", Fresh: false, Statement: "stale"},
		{ID: "sleep_canonical_comparison", Fresh: true, Domain: "sleep", Statement: "Сон короче среднего."},
	}}
	_, b := letterContext(in)
	if len(b.sources) != 2 || b.sources["B"][0] != "sleep_canonical_comparison" || letterLeadID(b) != "today_load" || strings.Contains(string(b.structured), "stale") {
		t.Fatal(string(b.structured))
	}
}
func TestEnergyStyleWarningStillRequiresReview(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Locale: "ru", Slot: "energy", Date: "2026-12-01", Facts: []health.DailyInsightNarrativeFact{{ID: "energy_authoritative_state", Fresh: true, Domain: "energy", Statement: "Утром 90, сейчас 46.", DisplayValues: []string{"90", "46"}}}}
	draft := func(s string) string {
		return `{"version":"today-ai-insight-v1","locale":"ru","slot":"energy","insight":{"text":"` + s + `","fact_ids":["energy_authoritative_state"],"alternative_action":""}}`
	}
	p := &dailyInsightTestProvider{responses: []string{draft("Запас снизился с 90 до 46."), `{"version":"today-ai-insight-review-v6","verdict":"reject","categories":["unsupported_fact_or_number"]}`}}
	var records []JournalAttempt
	ctx := WithInsightJournal(context.Background(), func(a JournalAttempt) { records = append(records, a) })
	out, err := GenerateTodayInsight(ctx, p, ProviderConfig{}, in, nil)
	if err == nil || out.Insight != nil || len(records) != 1 || records[0].StyleWarning != "90" || records[0].Reason != "unsupported_fact_or_number" || len(p.requests) != 2 {
		t.Fatalf("%v %#v", err, records)
	}
}

func TestDayStoryPairsOnlyFreshDayContext(t *testing.T) {
	in := health.AIInsightInput{Locale: "ru", Slot: "overall", Date: "2026-12-01", DayPart: "evening", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_energy_path", Fresh: true, Statement: "Снижение вечером."},
		{ID: "today_load", Fresh: true, Statement: "Самый активный час утром."},
		{ID: "today_steps", Fresh: true, Statement: "Сегодня.", DisplayValues: []string{"5000"}},
		{ID: "activity_recent_steps_trend", Fresh: true, Statement: "Средние.", DisplayValues: []string{"3000", "4000"}},
		{ID: "recent_workout", Fresh: true, Statement: "Сегодня · Ходьба · 20 мин"},
	}}
	check := func(lead string, count int) {
		t.Helper()
		b := eveningLetter(in, true)
		if letterLeadID(b) != lead || len(b.Observations) != count {
			t.Fatalf("%s: %s", lead, b.structured)
		}
	}
	check("today_steps", 3)
	in.Facts[4].Statement = "Вчера · Ходьба · 20 мин"
	check("today_steps", 2)
	in.Facts[2].Fresh = false
	check("today_energy_path", 2)
}

func TestSessionCitationRepairNeedsFullReview(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-11-21", Locale: "ru", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{{ID: "recent_workout", Fresh: true, Meaning: "completed_session_only", Statement: "Теннис · 58 мин. Сравнение с прошлой игрой."}}}
	draft := `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Игра в теннис длилась дольше, чем в прошлый раз.","fact_ids":["A"],"alternative_action":""}}`
	bad := strings.Replace(draft, `["A"]`, `["A","B"]`, 1)
	for _, correct := range []bool{false, true} {
		second := bad
		if correct {
			second = draft
		}
		p := &dailyInsightTestProvider{responses: []string{bad, second, `{"version":"today-ai-insight-review-v6","verdict":"reject","categories":["unsupported_fact_or_number"]}`}}
		var records []JournalAttempt
		ctx := WithInsightJournal(context.Background(), func(a JournalAttempt) { records = append(records, a) })
		out, err := GenerateLetter(ctx, p, ProviderConfig{}, in, nil)
		want := "local_invalid_fact_id"
		if correct {
			want = "unsupported_fact_or_number"
		}
		if err == nil || out.Insight != nil || len(records) != 2 || records[0].Reason != "local_invalid_fact_id" || records[1].Reason != want {
			t.Fatalf("%v %#v", err, records)
		}
	}
}

func TestSessionDayDoesNotImplyEnergyCost(t *testing.T) {
	in := health.AIInsightInput{Locale: "ru", Slot: "overall", Date: "2026-12-12", DayPart: "evening", Facts: []health.DailyInsightNarrativeFact{
		{ID: "recent_workout", Fresh: true, Statement: "Сегодня · Теннис · 58 мин"},
		{ID: "today_load", Fresh: true, Statement: "Пик вечером."},
		{ID: "energy_authoritative_state", Fresh: true, Statement: "К вечеру запас сил снизился."},
	}}
	_, b := letterContext(in)
	if letterLeadID(b) != "recent_workout" || len(b.sources) != 3 || b.sources["B"][0] != "today_load" || b.Observations[2].Required || b.sources["C"][0] != "energy_authoritative_state" {
		t.Fatal(string(b.structured))
	}
	in.Facts[0].ID = "today_energy_path"
	in.Facts[0].Statement = "Снижение днём."
	_, b = letterContext(in)
	section := &health.AIInsightSection{FactIDs: []string{"A"}}
	b.expand(section)
	if len(section.FactIDs) != 1 || section.FactIDs[0] != "" {
		t.Fatal("missing comparison accepted")
	}
}

func TestLetterOffersFreshDetailsWithoutChangingLead(t *testing.T) {
	in := health.AIInsightInput{Locale: "ru", Slot: "overall", Date: "2026-12-14", DayPart: "evening", Facts: []health.DailyInsightNarrativeFact{
		{ID: "sleep_recent_four_day_pattern", Fresh: true, Statement: "Сон длиннее."},
		{ID: "morning_comparison", Fresh: true, Statement: "Оценка выросла."},
		{ID: "today_stress", Fresh: true, Statement: "Днём спокойнее.", EditorLinks: []string{"today_rest"}},
		{ID: "today_rest", Fresh: true, Statement: "Пауза утром."},
		{ID: "today_steps", Fresh: false, Statement: "stale"},
		{ID: "derived", Fresh: true, Statement: "invalid", EditorLinks: []string{"today_steps"}},
	}}
	prompt, b := letterContext(in)
	if letterLeadID(b) != "sleep_recent_four_day_pattern" || len(b.sources) != 4 || strings.Contains(string(b.structured), "invalid") || strings.Contains(string(b.structured), "stale") || strings.Contains(prompt, "ровно одну фразу") {
		t.Fatal(string(b.structured))
	}
	s := &health.AIInsightSection{FactIDs: []string{"A", "C", "D"}}
	b.expand(s)
	if strings.Join(s.FactIDs, ",") != "sleep_recent_four_day_pattern,today_stress,today_rest" {
		t.Fatal(s.FactIDs)
	}
}

func TestReaderCopyProtectsComparisons(t *testing.T) {
	for _, s := range []string{"В среднем за прошлые три прогулки.", "Осталось больше половины утреннего запаса.", "За последние две ночи сон стал длиннее."} {
		if editorialDefect("overall", s) {
			t.Error(s)
		}
	}
	for _, s := range []string{"Четыре тысячи шагов.", "За ночь на сорок две минуты больше.", "Так день сложился с заметным контрастом."} {
		if !editorialDefect("overall", s) {
			t.Error(s)
		}
	}
	if observationLetter(26) != "Z" || observationLetter(27) != "AA" || observationLetter(53) != "BA" {
		t.Fatal("invalid citations")
	}
}

func TestEditorialWarningPreservesSpecificExcerpt(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-12-01", Locale: "ru", Slot: "overall", DayPart: "evening", Facts: []health.DailyInsightNarrativeFact{
		{ID: "sleep_recent_four_day_pattern", Fresh: true, Statement: "Сон длиннее."},
		{ID: "morning_comparison", Fresh: true, Statement: "Оценка выросла."},
	}}
	draft := `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Сон стал длиннее. Восстановление выше недавнего обычного уровня.","fact_ids":["A","B"],"alternative_action":""}}`
	p := &dailyInsightTestProvider{responses: []string{draft, `{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`}}
	var record JournalAttempt
	ctx := WithInsightJournal(t.Context(), func(a JournalAttempt) { record = a })
	out, err := GenerateLetter(ctx, p, ProviderConfig{}, in, nil)
	if err != nil || out.Insight == nil || out.Review == nil || len(p.requests) != 2 || record.StyleWarning != "недавнего обычного уровня" || !strings.Contains(string(p.requests[1].UserPayload), record.StyleWarning) {
		t.Fatal(err, len(p.requests), record.StyleWarning)
	}
}

func TestEveningLetterRejectsLiveRecovery(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Date: "2026-12-12", Locale: "ru", Slot: "overall", DayPart: "evening", Facts: []health.DailyInsightNarrativeFact{
		{ID: "sleep_recent_four_day_pattern", Fresh: true, Statement: "Сон длиннее."},
		{ID: "morning_comparison", Fresh: true, Statement: "Утром восстановление ниже обычного."},
	}}
	draft := `{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Сон стал длиннее, а сейчас восстановление оценивается как умеренное.","fact_ids":["A","B"],"alternative_action":""}}`
	p := &dailyInsightTestProvider{responses: []string{draft, draft}}
	out, err := GenerateLetter(context.Background(), p, ProviderConfig{}, in, nil)
	if err == nil || out.Insight != nil || len(p.requests) != 2 || !strings.Contains(string(p.requests[1].UserPayload), `"Excerpt":"сейчас восстановление"`) {
		t.Fatal(err, len(p.requests))
	}
	if liveRecovery.MatchString("Утром восстановление было выше обычного, а сейчас запас сил ниже привычного.") {
		t.Fatal("independent morning and evening comparisons blocked")
	}
}

func TestEveningReserveIsNotMorningRecovery(t *testing.T) {
	in := health.AIInsightInput{DayPart: "evening", Facts: []health.DailyInsightNarrativeFact{{ID: "energy_authoritative_state", Fresh: true}}}
	if timingMismatch(in, "И утром ещё оставалось больше половины запаса сил.") == "" {
		t.Fatal("missed shift to morning")
	}
	if timingMismatch(in, "К вечеру осталось больше половины утреннего запаса сил.") != "" {
		t.Fatal("valid timing")
	}
}

func TestLetterCanChooseBackgroundWithoutSuggestedLead(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Locale: "ru", Slot: "overall", Date: "2026-12-15", DayPart: "afternoon", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_load", Domain: "activity", Fresh: true, Statement: "Пик утром."},
		{ID: "morning_comparison", Domain: "recovery", Fresh: true, Statement: "Утром восстановление ниже обычного."},
		{ID: "today_stress", Domain: "stress", Fresh: true, Statement: "Днём стресс снизился."},
	}}
	prompt, b := letterContext(in)
	if letterLeadID(b) != "today_load" || !strings.Contains(prompt, "Можешь выбрать другой сюжет") || !strings.Contains(prompt, "500–900") {
		t.Fatal(prompt)
	}
	p := &dailyInsightTestProvider{responses: []string{
		`{"version":"today-ai-insight-v1","locale":"ru","slot":"overall","insight":{"text":"Днём стресс снизился.","fact_ids":["C"],"alternative_action":""}}`,
		`{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`}}
	out, err := GenerateLetter(context.Background(), p, ProviderConfig{}, in, nil)
	if err != nil || out.Insight == nil || len(p.requests) != 2 || out.Insight.FactIDs[0] != "today_stress" {
		t.Fatal(err, len(p.requests))
	}
}

func TestRecoveryWithoutDayPartMustRemainMorningOnly(t *testing.T) {
	in := health.AIInsightInput{Slot: "recovery"}
	if timingMismatch(in, "Текущее восстановление оценивается как умеренное.") == "" || timingMismatch(in, "Утреннее восстановление было ниже обычного, а текущее оценивается как умеренное.") == "" || timingMismatch(in, "Сейчас восстановление выше обычного.") == "" || timingMismatch(in, "Сегодня утром восстановление выше обычного.") != "" {
		t.Fatal("unanchored recovery on a reusable card")
	}
}

func TestRepeatedMorningComparisons(t *testing.T) {
	for _, s := range []string{
		"К вечеру запас снижался и днём, и вечером.",
		"К вечеру сил стало меньше. Снижение происходило в вечерние часы.",
		"Осталось совсем немного от утреннего запаса сил, утром его было заметно больше.",
		"От утреннего запаса осталось совсем немного — утром запас был заметно выше.",
		"Сейчас осталось больше половины утреннего запаса сил: за день он уменьшился, но пока не опустился ниже половины.",
		"Сейчас осталось больше половины утреннего запаса сил: энергия снизилась с утра, но заметная часть запаса сохраняется.",
	} {
		if !editorialDefect("energy", s) {
			t.Fatal(s)
		}
	}
	if editorialDefect("energy", "Утром запас был выше обычного. Осталось меньше половины утреннего запаса.") {
		t.Fatal("lost an independent comparison")
	}
	if editorialDefect("energy", "К вечеру осталось меньше половины утреннего запаса сил. Снижение отмечалось и днём, и вечером.") {
		t.Fatal("lost timing evidence")
	}
	if !editorialDefect("recovery", "Вчера утром оценка выросла, сегодня утром она ниже, чем вчера утром.") {
		t.Fatal("repetition missed")
	}
}

func TestRecordedSleepPeriodInDayLetter(t *testing.T) {
	f := health.DailyInsightNarrativeFact{ID: "sleep_recorded_comparison", Domain: "sleep", Fresh: true, Statement: "Сон за ночь: 7 ч; среднее 7 последних ночей, включая эту: 7 ч."}
	in := health.AIInsightInput{Date: "2026-12-15", Locale: "ru", Slot: "overall", Facts: []health.DailyInsightNarrativeFact{f}}
	for _, b := range []*editorBrief{diaryBrief(in), editorHeader(in)} {
		extendDayLetter(in, b)
		if len(b.Observations) != 1 || !strings.Contains(b.Observations[0].Observation, "7 последних ночей по сегодняшнюю ночь") || in.Facts[0].Statement != f.Statement {
			t.Fatal(b.Observations)
		}
	}
}

func TestLetterOffersLongerEveningStoryWithSameEvidence(t *testing.T) {
	in := health.AIInsightInput{Locale: "ru", Slot: "overall", Date: "2026-12-15", DayPart: "day", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_load", Fresh: true, Statement: "Пик утром.", EditorSummary: "Пик утром."},
	}}
	day, brief := letterContext(in)
	in.DayPart = "evening"
	night, later := letterContext(in)
	if day == night || !strings.Contains(day, dayStyle) || !strings.Contains(night, eveningStyle) || !strings.HasSuffix(day, dayEvidence) || !strings.HasSuffix(night, dayEvidence) || len(brief.sources) == 0 || len(brief.sources) != len(later.sources) {
		t.Fatal("day part must only change the writing guidance for the same single fact")
	}
}

func TestSelectedLetterStory(t *testing.T) {
	in := health.AIInsightInput{Locale: "ru", Slot: "overall", DayPart: "evening", Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_load", Fresh: true, Statement: "Пик утром."},
		{ID: "sleep_score_factors", Fresh: true, Statement: "Сон."},
	}}
	hash := health.AIInsightInputHash(in)
	in.Story = &health.InsightStory{IDs: []string{"today_load"}, Memory: []string{"private habit"}}
	_, b := letterContext(in)
	if letterLeadID(b) != "today_load" || !strings.Contains(string(b.structured), "private habit") || hash != health.AIInsightInputHash(in) {
		t.Fatal("writer context")
	}
	in.Facts[0].Fresh = false
	if selectDayStory(in, b) {
		t.Fatal("stale selection")
	}
	for _, body := range []string{"🌜 Длинная ночь\n\nДлинная ночь.", "🌜 Ночь\n\nСон длиннее.\n\nСон длиннее.", "По правилам проверки это неизвестно."} {
		if editorialExcerpt("overall", body) == "" {
			t.Fatal(body)
		}
	}
}

func TestStoryPathNeedsEnergyButNotActivityCitation(t *testing.T) {
	in := health.AIInsightInput{Locale: "ru", Slot: "overall", Story: &health.InsightStory{IDs: []string{"today_energy_path", "energy_authoritative_state", "today_load"}}}
	for _, id := range in.Story.IDs {
		in.Facts = append(in.Facts, health.DailyInsightNarrativeFact{ID: id, Statement: id, Fresh: true})
	}
	_, b := letterContext(in)
	for _, letters := range [][]string{{"A"}, {"A", "B"}} {
		section := &health.AIInsightSection{FactIDs: letters}
		b.expand(section)
		if (section.FactIDs[0] == "") != (len(letters) == 1) {
			t.Fatal(section.FactIDs)
		}
	}
}

func TestStoryBackgroundKeepsRelevantComparisons(t *testing.T) {
	in := health.AIInsightInput{Locale: "ru", Slot: "overall", Story: &health.InsightStory{Theme: "session", IDs: []string{"recent_workout"}}, Facts: []health.DailyInsightNarrativeFact{
		{ID: "recent_workout", Fresh: true, Statement: "Сегодня · Теннис · средний пульс ниже."},
		{ID: "today_stress", Fresh: true, Statement: "Порог нагрузки."},
		{ID: "energy_authoritative_state", Fresh: true, Statement: "Остаток сил."},
	}}
	_, b := letterContext(in)
	if len(b.Observations) != 1 || !strings.Contains(b.Observations[0].Observation, "средний пульс") || len(in.Facts) != 3 {
		t.Fatal(b.Observations)
	}
	if !storyBackground("energy", in.Facts[2]) || !storyBackground("stress", in.Facts[1]) || storyBackground("sleep", in.Facts[2]) {
		t.Fatal("background scope")
	}
	if editorialExcerpt("overall", "Самым заметным из перечисленных вкладов стала ВСР.") == "" {
		t.Fatal("internal wording")
	}
}

func TestStoryCopyReferences(t *testing.T) {
	in := health.AIInsightInput{Story: &health.InsightStory{Theme: "energy"}, Facts: []health.DailyInsightNarrativeFact{{ID: "recent_workout", Fresh: true, EditorSummary: "Прогулка заняла меньше времени, чем в среднем за три предыдущие прогулки."}}}
	if storyCopyIssue(in, "Прогулка длилась меньше, чем три предыдущие, но пульс был выше.") == "" || storyCopyIssue(in, "Прогулка длилась меньше, чем в среднем три предыдущие.") != "" {
		t.Fatal("comparison scope")
	}
	in.Story.Theme = "activity"
	if storyCopyIssue(in, "🌤 Утро выделилось\n\nПо записям самый активный час пришёлся на утро.") == "" {
		t.Fatal("overbroad headline")
	}
	if editorialExcerpt("overall", "Среди его вкладов первым шёл сон.") == "" {
		t.Fatal("calculation wording")
	}
}

func TestWriterOmitsSampleCountsOnly(t *testing.T) {
	for _, tc := range []struct{ id, raw, want string }{
		{"load_coverage", "Among 21 completed hours with recorded active energy, the highest hour accounts for 26% of that recorded energy only.", "Among completed hours with recorded active energy, the highest hour accounts for 26% of that recorded energy only."},
		{"sleep_phase_reference", "Last night vs personal medians over 28 comparable nights in previous 30 days: REM 100 min (23%)", "Last night vs personal medians over comparable nights in the preceding thirty days: REM 100 min (23%)"},
	} {
		f := health.DailyInsightNarrativeFact{ID: tc.id, Statement: tc.raw, Fresh: true}
		in := health.AIInsightInput{Locale: "ru", Slot: "overall", Story: &health.InsightStory{Theme: "sleep", IDs: []string{tc.id}}, Facts: []health.DailyInsightNarrativeFact{f}}
		if got := storyWording(f); got != tc.want {
			t.Fatal(got)
		}
		if tc.id == "sleep_phase_reference" {
			_, b := letterContext(in)
			if b.Observations[0].Observation != tc.want || in.Facts[0].Statement != tc.raw {
				t.Fatal(b.Observations)
			}
		}
	}
}

func TestStyleAdviceCannotBypassNumericValidation(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Locale: "ru", Slot: "energy", Date: "2026-12-01", Facts: []health.DailyInsightNarrativeFact{{ID: "energy_authoritative_state", Fresh: true, Domain: "energy", Statement: "Сейчас 46.", DisplayValues: []string{"46"}}}}
	for _, body := range []string{"Осталось сорок два балла.", "Осталось 42 балла."} {
		draft := `{"version":"today-ai-insight-v1","locale":"ru","slot":"energy","insight":{"text":"` + body + `","fact_ids":["energy_authoritative_state"],"alternative_action":""}}`
		p := &dailyInsightTestProvider{responses: []string{draft, draft}}
		var a JournalAttempt
		ctx := WithInsightJournal(t.Context(), func(record JournalAttempt) { a = record })
		out, err := GenerateTodayInsight(ctx, p, ProviderConfig{}, in, nil)
		if err == nil || out.Insight != nil || a.Reason != "local_unsupported_number" || a.Review.Calls != 0 {
			t.Fatal(err, a.Reason)
		}
	}
}

func TestPartialEvidenceOnlyForCitedDomains(t *testing.T) {
	in := health.AIInsightInput{DomainStates: []health.AIInsightDomainState{{Domain: "sleep", DataState: "partial"}}, Facts: []health.DailyInsightNarrativeFact{{ID: "a", Domain: "activity"}, {ID: "s", Domain: "sleep"}}}
	for _, id := range []string{"a", "s"} {
		var a JournalAttempt
		a.candidate(&health.AIInsightSection{FactIDs: []string{id}}, in)
		if a.PartialEvidence != (id == "s") {
			t.Fatal(id)
		}
	}
}
