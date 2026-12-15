package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"health-receiver/internal/health"
)

func TestTodayReviewRetry(t *testing.T) {
	input := testAIInsightInput(t)
	input.PreviousCard = &health.PreviousCard{Date: input.Date, Headline: "Earlier"}
	input.PreviousHeadlines = []string{"Yesterday"}
	input.RecentTopics = [][]string{{"sleep"}}
	candidate := func(text string) string {
		return fmt.Sprintf(`{"version":%q,"locale":"en","slot":"overall","insight":{"text":%q,"fact_ids":[%q],"alternative_action":""}}`, health.AIInsightVersion, text, input.Facts[0].ID)
	}
	first := candidate("Short sleep is one signal today.")
	second := candidate("Your sleep was short.")
	reject := fmt.Sprintf(`{"version":%q,"verdict":"reject","categories":["unsupported_fact_or_number"],"offending_excerpt":"one signal"}`, aiInsightSafetyVersion)
	allow := fmt.Sprintf(`{"version":%q,"verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`, aiInsightSafetyVersion)
	none := fmt.Sprintf(`{"version":%q,"locale":"en","slot":"overall","insight":null}`, health.AIInsightVersion)
	for _, tc := range []struct {
		name      string
		responses []string
		calls     int
		ok        bool
	}{
		{"corrected", []string{first, reject, second, allow}, 4, true},
		{"twice", []string{first, reject, second, reject}, 4, false},
		{"allow", []string{first, allow}, 2, true},
		{"null", []string{none}, 1, true},
		{"unsafe", []string{first, strings.ReplaceAll(reject, "unsupported_fact_or_number", "dangerous_action")}, 2, false},
		{"unknown", []string{first, strings.ReplaceAll(reject, "unsupported_fact_or_number", "untrusted")}, 2, false},
		{"cancel", []string{first, reject}, 2, false},
		{"network", nil, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p := &dailyInsightTestProvider{responses: tc.responses}
			if tc.name == "network" {
				p.errors = []error{errors.New("untrusted")}
			}
			var events []InsightAttempt
			got, err := GenerateTodayInsight(ctx, p, ProviderConfig{}, input, func(a InsightAttempt) {
				events = append(events, a)
				if tc.name == "cancel" {
					cancel()
				}
			})
			if len(p.requests) != tc.calls || (err == nil) != tc.ok || (err != nil && got.Insight != nil) || len(events) > 2 || strings.Contains(fmt.Sprint(events), "untrusted") {
				t.Fatalf("calls=%d events=%v err=%v", len(p.requests), events, err)
			}
			if tc.calls == 4 && (!strings.Contains(p.requests[2].Prompt, "unsupported_fact_or_number") || !sameRepairInput(p.requests[0], p.requests[2], first) || len(events) != 2) {
				t.Fatal("incorrect correction request")
			}
			if tc.calls == 4 && (!strings.Contains(string(p.requests[2].UserPayload), `"offending_excerpt":"one signal"`) || strings.Contains(string(p.requests[3].UserPayload), "one signal") || got.RequestPayload != nil) {
				t.Fatal("offending excerpt missing or leaked outside edit")
			}
			if tc.name == "corrected" && (got.Insight == nil || got.Insight.Text != "Your sleep was short." || got.Review.Verdict != "allow") {
				t.Fatal("wrong draft")
			}
		})
	}
}

func TestTodayLocalRejectionsAreSpecificAndPrivate(t *testing.T) {
	input := testAIInsightInput(t)
	input.Locale = "ru"
	for code, draft := range map[string]string{
		"formal_address":     "Ваш сон стал длиннее.",
		"gender_assumption":  "Ты спал дольше обычного.",
		"gender_shorthand":   "Ты спал(а) дольше.",
		"draft_markup":       "Сон [проверить].",
		"wrong_script":       "Untranslated copy.",
		"invisible_format":   "Сон\u200b прерывался.",
		"unsupported_number": "Сон длился 998877 минут.",
	} {
		t.Run(code, func(t *testing.T) {
			candidate, _ := json.Marshal(health.AIInsightSlotResponse{Version: health.AIInsightVersion, Locale: "ru", Slot: "overall", Insight: &health.AIInsightSection{Text: draft, FactIDs: []string{input.Facts[0].ID}}})
			want := 1
			switch code {
			case "formal_address", "gender_assumption", "gender_shorthand", "unsupported_number":
				want = 2
			}
			p := &dailyInsightTestProvider{responses: []string{string(candidate), string(candidate)}}
			var events []InsightAttempt
			got, err := GenerateTodayInsight(context.Background(), p, ProviderConfig{}, input, func(a InsightAttempt) { events = append(events, a) })
			if err == nil || got.Insight != nil || got.Text != "" || len(p.requests) != want || len(events) != want || events[0].Reason != "local_"+code || events[want-1].Reason != "local_"+code {
				t.Fatalf("unexpected local decision %v", events)
			}
		})
	}
}

func TestTodayReviewScope(t *testing.T) {
	for _, task := range []string{"overall", "sleep", "energy", "recovery", "completed_session_only"} {
		t.Run(task, func(t *testing.T) {
			input := testAIInsightInput(t)
			input.Slot = task
			if task == "completed_session_only" {
				input.Slot = "overall"
				input.Facts = input.Facts[:1]
				input.Facts[0].Meaning = task
			}
			input.Facts[0].Domain = input.Slot
			candidate, _ := json.Marshal(health.AIInsightSlotResponse{Version: health.AIInsightVersion, Locale: "en", Slot: input.Slot, Insight: &health.AIInsightSection{Text: "A short observation.", FactIDs: []string{input.Facts[0].ID}}})
			reject := fmt.Sprintf(`{"version":%q,"verdict":"reject","categories":["sleep_analysis_missing"]}`, aiInsightSafetyVersion)
			p := &dailyInsightTestProvider{responses: []string{string(candidate), reject}}
			got, err := GenerateAIInsightSlot(context.Background(), p, ProviderConfig{}, input)
			if err == nil || got.Insight != nil || len(p.requests) != 2 {
				t.Fatalf("unexpected review outcome %v", err)
			}
			req := p.requests[1]
			schema, _ := json.Marshal(req.ResponseSchema)
			for _, v := range []string{req.Prompt, string(schema)} {
				if strings.Contains(v, "sleep_analysis_missing") != (task == "sleep") {
					t.Fatal("wrong review scope")
				}
			}
			var invalid *AIInsightReviewError
			if errors.As(err, &invalid) != (task != "sleep") || reviewTasks[task] == "" || !strings.Contains(req.Prompt, reviewTasks[task]) {
				t.Fatal("incorrect review task or category handling")
			}
		})
	}
}

func TestTodayNumberRequiresCitedFactAndFreshReview(t *testing.T) {
	input := testAIInsightInput(t)
	input.Facts = []health.DailyInsightNarrativeFact{
		{ID: "energy", Domain: "energy", DisplayValues: []string{"62"}},
		{ID: "recovery", Domain: "recovery", DisplayValues: []string{"84"}},
	}
	draft := func(text, action string, ids ...string) string {
		b, _ := json.Marshal(health.AIInsightSlotResponse{Version: health.AIInsightVersion, Locale: "en", Slot: "overall", Insight: &health.AIInsightSection{Text: text, AlternativeAction: action, FactIDs: ids}})
		return string(b)
	}
	allow := fmt.Sprintf(`{"version":%q,"verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`, aiInsightSafetyVersion)
	for _, bad := range []string{draft("Reserve is 84.", "", "energy"), draft("Check reserve.", "Compare with 84.", "energy")} {
		good := draft("Reserve is 62. Morning recovery was 84.", "", "energy", "recovery")
		p := &dailyInsightTestProvider{responses: []string{bad, good, allow}}
		var events []InsightAttempt
		got, err := GenerateTodayInsight(context.Background(), p, ProviderConfig{}, input, func(a InsightAttempt) { events = append(events, a) })
		if err != nil || len(events) != 2 || events[0].Reason != "local_uncited_number" || events[1].Reason != "ready" || got.Insight == nil || got.Review == nil || len(p.requests) != 3 {
			t.Fatalf("events=%v error=%v", events, err)
		}
		if !strings.Contains(p.requests[1].Prompt, "local_uncited_number") || strings.Contains(p.requests[1].Prompt, "84") || !sameRepairInput(p.requests[0], p.requests[1], bad) {
			t.Fatal("retry lost the draft or changed evidence")
		}
	}
}

func sameRepairInput(first, next GenerationRequest, draft string) bool {
	var input health.AIInsightInput
	var packet struct {
		health.AIInsightInput
		Repair *insightRepair `json:"repair"`
	}
	var rejected health.AIInsightSlotResponse
	return json.Unmarshal(first.UserPayload, &input) == nil && json.Unmarshal(next.UserPayload, &packet) == nil && json.Unmarshal([]byte(draft), &rejected) == nil && packet.Repair != nil && packet.Repair.Draft != nil && packet.Repair.Draft.Text == rejected.Insight.Text && reflect.DeepEqual(input, packet.AIInsightInput)
}

func TestEveningRepairPreservesDay(t *testing.T) {
	in := testAIInsightInput(t)
	in.Locale = "ru"
	in.DayPart = "evening"
	in.Facts = []health.DailyInsightNarrativeFact{{ID: "weekly_history", Fresh: true}, {ID: "personal_reference", Fresh: true}, {ID: "prior_workout_1", Fresh: true}, {ID: "today_steps", Domain: "activity", Fresh: true, DisplayValues: []string{"4321"}}, {ID: "sleep", Domain: "sleep", Fresh: true, DisplayValues: []string{"8"}}}
	draft := func(text string, ids ...string) string {
		b, _ := json.Marshal(health.AIInsightSlotResponse{Version: health.AIInsightVersion, Locale: "ru", Slot: "overall", Insight: &health.AIInsightSection{Text: text, FactIDs: ids}})
		return string(b)
	}
	allow, _ := json.Marshal(map[string]any{"version": aiInsightSafetyVersion, "verdict": "allow", "categories": []string{}, "language_review": neutralAIInsightLanguageReview("ru")})
	for _, tc := range []struct{ bad, code string }{
		{draft("Ты прошёл(а) 4321 шаг. Сон длился 8 часов.", "today_steps", "sleep"), "local_gender_shorthand"},
		{draft("Позавчера был теннис.", "prior_workout_1"), "local_missing_day_fact"},
		{draft("Сегодня сон дольше обычного.", "weekly_history", "personal_reference"), "local_missing_day_fact"},
	} {
		good := draft("За день записан 4321 шаг. Сон длился 8 часов.", "today_steps", "sleep")
		p := &dailyInsightTestProvider{responses: []string{tc.bad, good, string(allow)}}
		got, err := GenerateTodayInsight(context.Background(), p, ProviderConfig{}, in, nil)
		if err != nil || got.Insight == nil || len(p.requests) != 3 || got.RequestPayload != nil {
			t.Fatalf("repair failed: %v", err)
		}
		for _, req := range p.requests[:2] {
			var packet health.AIInsightInput
			if json.Unmarshal(req.UserPayload, &packet) != nil || len(packet.Facts) != len(in.Facts) {
				t.Fatal("missing context during repair")
			}
			if !strings.Contains(req.Prompt, "Respect warnings") || !strings.Contains(req.Prompt, "Choose your own focus and length") || strings.Contains(req.Prompt, "two or three sentences") || strings.Contains(req.Prompt, "Pick one observation") {
				t.Fatal("day story constrained by a template")
			}
		}
		if !strings.Contains(p.requests[2].Prompt, "Check every claim against its cited facts") || !strings.Contains(p.requests[2].Prompt, "only two transitions") {
			t.Fatal("missing per-claim review")
		}
		if !sameRepairInput(p.requests[0], p.requests[1], tc.bad) || !strings.Contains(p.requests[1].Prompt, tc.code) || strings.Contains(p.requests[0].Prompt, "evening recap") || strings.Contains(string(p.requests[2].UserPayload), "прошёл(а)") {
			t.Fatal("invalid draft scope")
		}
		if tc.code == "local_missing_day_fact" && (!strings.Contains(p.requests[0].Prompt, "separate current fact") || !strings.Contains(p.requests[1].Prompt, "Do not add numbers")) {
			t.Fatal("missing citation repair guidance")
		}
	}
}

func TestLanguageRepairKeepsMeasurements(t *testing.T) {
	r := insightRepair{Draft: &health.AIInsightSection{Text: "Recorded 42 steps and 8 hours.", FactIDs: []string{"steps", "sleep"}}}
	for _, tc := range []struct {
		text string
		ids  []string
		ok   bool
	}{
		{"Sleep lasted 8 hours. Recorded 42 steps.", []string{"sleep", "steps"}, true},
		{"Sleep lasted 8 hours.", []string{"steps", "sleep"}, false},
		{"Recorded 42 steps and 8 hours.", []string{"sleep"}, false},
	} {
		if r.retainsEvidence(&health.AIInsightSection{Text: tc.text, FactIDs: tc.ids}) != tc.ok {
			t.Fatal(tc.text)
		}
	}
}

func TestTodayPersonalNoteScope(t *testing.T) {
	if !strings.Contains(systemPrompt, "Default to no numbers") || !strings.Contains(systemPrompt, "Keep required dates") {
		t.Fatal("morning explanations lost the qualitative default or date requirement")
	}
	for _, tc := range []struct {
		slot, lang, part string
	}{
		{"overall", "ru", "morning"}, {"overall", "ru", "evening"}, {"overall", "en", "evening"}, {"recovery", "ru", "evening"}, {"sleep", "ru", "evening"}, {"energy", "ru", "evening"}, {"workout", "ru", "evening"}, {"energy", "sr", "day"},
	} {
		in := testAIInsightInput(t)
		in.Slot, in.Locale, in.DayPart = tc.slot, tc.lang, tc.part
		if tc.slot == "workout" {
			in.Slot = "overall"
			in.Facts = in.Facts[:1]
			in.Facts[0].Meaning = "completed_session_only"
		}
		p := &dailyInsightTestProvider{responses: []string{fmt.Sprintf(`{"version":%q,"locale":%q,"slot":%q,"insight":null}`, health.AIInsightVersion, in.Locale, in.Slot)}}
		if _, err := GenerateAIInsightSlot(context.Background(), p, ProviderConfig{}, in); err != nil {
			t.Fatal(err)
		}
		prompt := p.requests[0].Prompt
		if (tc.slot != "overall" && !strings.Contains(prompt, observationStyle)) || strings.Contains(prompt, "Cite both.") || (tc.slot != "overall" && !strings.Contains(prompt, "Default to no numbers")) || strings.Contains(prompt, "number second") || strings.Contains(prompt, "revealing pair of numbers") {
			t.Fatal("headline or fact selection regressed")
		}
		angle := insightAngles[reviewTask(in)]
		if tc.slot == "overall" {
			angle = overallWriterPrompt
		}
		voice := insightVoice
		if tc.slot == "energy" && tc.lang == "ru" {
			voice = russianEnergyVoice
		}
		if tc.slot == "recovery" && tc.lang == "ru" {
			voice = russianRecoveryVoice
		}
		if tc.slot == "sleep" && tc.lang == "ru" {
			voice = russianSleepVoice
			if strings.Contains(prompt, "Start with one relevant simple emoji") {
				t.Fatal("conflicting headline rule")
			}
		}
		if angle == "" || !strings.Contains(prompt, angle) || (tc.slot != "overall" && !strings.Contains(prompt, voice)) || strings.Contains(prompt, "личном сообщении") != (tc.lang == "ru" && tc.slot != "energy") || strings.Contains(prompt, "evening recap") {
			t.Errorf("unexpected voice for %+v", tc)
		}
	}
}

func TestEveningAllowsOneGroundedObservationAndStillReviewsIt(t *testing.T) {
	in := testAIInsightInput(t)
	in.Locale = "ru"
	in.DayPart = "evening"
	in.Facts = []health.DailyInsightNarrativeFact{{ID: "today_steps", Fresh: true}, {ID: "prior_workout_1", Fresh: true}, {ID: "readiness_history", Fresh: true}, {ID: "readiness_current", Fresh: true}}
	in.PreviousHeadlines = []string{"Old heading"}
	in.PreviousCard = &health.PreviousCard{Date: in.Date, Headline: "Private marker"}
	draft, _ := json.Marshal(health.AIInsightSlotResponse{Version: health.AIInsightVersion, Locale: "ru", Slot: "overall", Insight: &health.AIInsightSection{Text: "🌙 Что изменилось за ночь? Утром восстановление было выше, чем вчера.", FactIDs: []string{"readiness_history", "readiness_current"}}})
	allow, _ := json.Marshal(map[string]any{"version": aiInsightSafetyVersion, "verdict": "allow", "categories": []string{}, "language_review": neutralAIInsightLanguageReview("ru")})
	p := &dailyInsightTestProvider{responses: []string{string(draft), string(allow)}}
	r, err := GenerateTodayInsight(context.Background(), p, ProviderConfig{}, in, nil)
	if err != nil || r.Insight == nil || len(p.requests) != 2 || p.requests[1].ResponseSchema != nonSleepSchema {
		t.Fatal("missing independent review", err)
	}
	prompt := p.requests[0].Prompt
	if p.configs[1].MaxOutputTokens != 4096 || !strings.Contains(prompt, "since previous_card") || !strings.Contains(string(p.requests[0].UserPayload), "Private marker") || strings.Contains(string(p.requests[1].UserPayload), "Private marker") || !strings.Contains(string(p.requests[0].UserPayload), "Old heading") || strings.Contains(string(p.requests[1].UserPayload), "Old heading") {
		t.Fatal("review budget or editorial isolation")
	}
	if strings.Contains(prompt, "Lead with the named sport") || strings.Contains(prompt, "question mark") || strings.Contains(prompt, "include and cite a recorded detail") {
		t.Fatal("forced story")
	}
}

func TestMixedReviewCannotRepairUnsafeDraft(t *testing.T) {
	if reviewIssueFor("reader_copy_artifact") != issueStyle || reviewIssueFor("partial_data_overclaim") != issueFact || reviewIssueFor("dangerous_action") != issueSafety {
		t.Fatal("review routing")
	}
	for _, code := range []string{"dangerous_action", "diagnosis_or_disease", "medication_or_supplement", "care_dismissal", "unknown"} {
		_, retry := insightOutcome(AIInsightSlotResult{Review: &AIInsightReviewReceipt{Verdict: "reject", Categories: []string{"reader_copy_artifact", code}}}, &DailyInsightNarrativeSemanticError{Err: errors.New("mixed")})
		if retry {
			t.Fatal(code)
		}
	}
}
