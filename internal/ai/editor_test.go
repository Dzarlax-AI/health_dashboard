package ai

import (
	"health-receiver/internal/health"
	"strings"
	"testing"
)

func TestEditorIsolation(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Slot: "overall", Locale: "en", DayPart: "evening", PreviousHeadlines: []string{"secret"}, Siblings: []health.AIInsightSibling{{Text: "neighbor"}}, Facts: []health.DailyInsightNarrativeFact{
		{ID: "energy_same_hour", Fresh: true, Statement: "Evidence 817", EditorSummary: "Energy higher than usual at this hour.", EditorLinks: []string{"energy_authoritative_state"}},
		{ID: "energy_authoritative_state", Fresh: true, Statement: "Current energy score."}}}
	in.DailyGuidance.ActionMode = "rest"
	const writer = `{"version":"today-ai-insight-v1","locale":"en","slot":"overall","insight":{"text":"Your energy is higher than usual at this hour.","fact_ids":["A"],"alternative_action":""}}`
	const reject = `{"version":"today-ai-insight-review-v6","verdict":"reject","categories":["unsupported_fact_or_number"],"offending_excerpt":"higher"}`
	const allow = `{"version":"today-ai-insight-review-v6","verdict":"allow","categories":[],"language_review":{"text":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""},"alternative_action":{"reader_gender":"neutral","serbian_ai_voice":"not_applicable","evidence":""}}}`
	p := &dailyInsightTestProvider{responses: []string{writer, reject, writer, allow}}
	r, err := GenerateEditedTodayInsight(t.Context(), p, ProviderConfig{}, in, nil)
	if err != nil || r.Insight == nil || strings.Join(r.Insight.FactIDs, ",") != "energy_same_hour,energy_authoritative_state" || len(p.requests) != 4 {
		t.Fatal(err, len(p.requests))
	}
	for i, q := range p.requests {
		s := string(q.UserPayload)
		if strings.Contains(s, "secret") {
			t.Fatal(s)
		}
		for _, marker := range []string{"neighbor", "817", "energy_authoritative_state", "energy_same_hour"} {
			if strings.Contains(s, marker) != (i%2 == 1) {
				t.Fatal(i, s)
			}
		}
		if i%2 == 0 && (!strings.Contains(s, "rest") || strings.Contains(s, "repair") != (i == 2)) {
			t.Fatal(s)
		}
		if i%2 == 1 && p.configs[i].MaxOutputTokens != 4096 {
			t.Fatal("review limit")
		}
	}
	for _, bad := range []string{`"D"`, `"A","A"`, `"energy_same_hour"`} {
		p = &dailyInsightTestProvider{responses: []string{strings.Replace(writer, `"A"`, bad, 1)}}
		if _, err := GenerateEditedTodayInsight(t.Context(), p, ProviderConfig{}, in, nil); err == nil || len(p.requests) != 1 {
			t.Fatal(bad)
		}
	}
	in.Facts[1].Fresh = false
	if len(newEditorBrief(in).Observations) != 0 {
		t.Fatal("broken link")
	}
	p = &dailyInsightTestProvider{}
	if r, err := GenerateEditedTodayInsight(t.Context(), p, ProviderConfig{}, in, nil); err != nil || r.Insight != nil || len(p.requests) > 0 {
		t.Fatal("empty packet should skip generation")
	}
}
func TestEditorSelection(t *testing.T) {
	in := health.AIInsightInput{Date: "today", PreviousCard: &health.PreviousCard{Date: "today", Updated: []string{"today_stress"}}}
	for _, id := range []string{"today_rest", "today_load", "today_stress", "recent_workout", "today_energy_change", "prior_workout_1"} {
		in.Facts = append(in.Facts, health.DailyInsightNarrativeFact{ID: id, Fresh: true, EditorSummary: "observed"})
	}
	b := newEditorBrief(in)
	if len(b.Observations) != 1 || !b.Observations[0].Required || b.sources["A"][0] != "recent_workout" {
		t.Fatal(b)
	}

	in.Facts[3].Fresh = false
	if b = newEditorBrief(in); len(b.Observations) != 1 || b.sources["A"][0] != "today_stress" {
		t.Fatal(b)
	}
}

func TestEveningFocus(t *testing.T) {
	in := health.AIInsightInput{DayPart: "evening", Facts: []health.DailyInsightNarrativeFact{
		{ID: "readiness_current", Fresh: true, HasPersonalPattern: true, EditorSummary: "Recovery rose."},
		{ID: "today_load", Fresh: true, EditorSummary: "Peak activity was in the morning."},
	}}
	if b := newEditorBrief(in); len(b.Observations) != 1 || b.sources["A"][0] != "today_load" {
		t.Fatal(b)
	}
	in.DayPart = "morning"
	if b := newEditorBrief(in); b.sources["A"][0] != "readiness_current" {
		t.Fatal(b)
	}
}

func TestEditorDistinguishesActivityFromReserve(t *testing.T) {
	in := health.AIInsightInput{DailyGuidance: health.AIInsightServerView{ActionMode: "rest"}, DomainStates: []health.AIInsightDomainState{{Domain: "energy", DataState: "partial"}}, Facts: []health.DailyInsightNarrativeFact{{ID: "today_load", Domain: "activity", Fresh: true, EditorSummary: "Highest recorded active energy among completed hours during morning"}}}
	b := newEditorBrief(in)
	if len(b.Limits) != 0 || b.Warning == "" || !strings.Contains(b.Observations[0].Observation, "most active recorded hour so far was in the morning") {
		t.Fatal(b)
	}
	in.Facts[0] = health.DailyInsightNarrativeFact{ID: "energy_authoritative_state", Domain: "energy", Fresh: true, EditorSummary: "Energy was higher."}
	if len(newEditorBrief(in).Limits) != 1 {
		t.Fatal("missing relevant limitation")
	}
}
