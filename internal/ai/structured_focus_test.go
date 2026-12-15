package ai

import (
	"encoding/json"
	"health-receiver/internal/health"
	"strings"
	"testing"
)

func TestStructuredFocus(t *testing.T) {
	in := health.AIInsightInput{Version: health.AIInsightInputVersion, Locale: "ru", Slot: "overall", DayPart: "evening", Date: "2026-12-14", Facts: []health.DailyInsightNarrativeFact{
		{ID: "recent_workout", Fresh: true, EditorSummary: "Completed today: Ходьба. Короче среднего по трём предыдущим тренировкам этого вида.", Statement: "private"},
		{ID: "today_workout_2", Fresh: true, EditorSummary: "Тренировка — Теннис."},
	}}
	in.Facts[0].Domain = "activity"
	in.Facts[0].EditorLinks = []string{"linked"}
	in.Facts = append(in.Facts, health.DailyInsightNarrativeFact{ID: "linked", Fresh: true, Domain: "sleep"})
	in.DomainStates = []health.AIInsightDomainState{{Domain: "energy", DataState: "partial"}, {Domain: "activity", DataState: "fresh"}, {Domain: "sleep", DataState: "partial"}}
	plain := PickFocus(in, []string{"archive"})
	story, err := plain.Structured()
	if err != nil {
		t.Fatal(err)
	}
	prompt, payload, err := story.brief.request(&insightRepair{})
	if err != nil || prompt != focusPrompt || !json.Valid(payload) || plain.brief.structured != nil {
		t.Fatal("invalid serialization")
	}
	if !strings.Contains(string(payload), `"incomplete_domains":["sleep"]`) || len(plain.brief.Limits) != 1 || len(story.input.DomainStates) != 3 {
		t.Fatal("lost linked limit or leaked unrelated gap")
	}
	for _, bad := range []string{"Ходьба", "Теннис", "private", "archive", "Completed", "observation", "warning", "recent_workout"} {
		if strings.Contains(string(payload), bad) {
			t.Fatal(bad)
		}
	}
	for _, good := range []string{"walking", "tennis", "shorter"} {
		if !strings.Contains(string(payload), good) {
			t.Fatal(good)
		}
	}
	in.Facts[0].EditorSummary = "Unmapped"
	if _, err := PickFocus(in, nil).Structured(); err == nil {
		t.Fatal("unmapped source")
	}
}
func TestStructuredMorning(t *testing.T) {
	f := health.DailyInsightNarrativeFact{ID: "morning_comparison", Statement: `Confirmed. {"vs_yesterday":-1,"vs_prior_28_day_median":0,"story":"Today the change was smaller than yesterday."}`}
	v := focusFields(f)
	if v["vs_yesterday"] != "lower" || v["vs_personal_median_28d"] != "equal" || v["absolute_change_vs_previous_change"] != "smaller" || v["yesterday_vs_day_before"] != nil {
		t.Fatal(v)
	}
}
