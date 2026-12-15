package ai

import (
	"health-receiver/internal/health"
	"strings"
	"testing"
)

func TestDiary(t *testing.T) {
	in := health.AIInsightInput{Date: "2026-12-14", Slot: "overall", Locale: "ru", PreviousHeadlines: []string{"secret"}, Facts: []health.DailyInsightNarrativeFact{
		{ID: "today_rest", Fresh: true, EditorSummary: "A nap was recorded today. Its effect on energy is unknown.", Statement: "private 777"},
		{ID: "prior_workout_1", Fresh: true, Meaning: "completed session on 2026-12-12", EditorSummary: "Теннис."},
		{ID: "history_sleep_min_2026-12-13", Window: "2026-12-13", Fresh: true, EditorSummary: "Сон был короче.", EditorLinks: []string{"missing"}},
		{ID: "history_sleep_min_2026-12-07", Window: "2026-12-07", Fresh: true, EditorSummary: "Старое."},
	}}
	b := diaryBrief(in)
	if len(b.Observations) != 2 || !strings.HasPrefix(b.Observations[0].Observation, "Позавчера") || !strings.Contains(b.Observations[1].Observation, "дневной сон") {
		t.Fatal(b)
	}
	draft := &health.AIInsightSection{Text: "Сегодня был дневной сон.", FactIDs: []string{"B"}}
	b.expand(draft)
	if len(draft.FactIDs) != 1 || draft.FactIDs[0] != "today_rest" {
		t.Fatal(draft)
	}
	for _, reason := range []string{"", "reader_copy_artifact"} {
		prompt, data, err := b.request(&insightRepair{Reason: reason})
		if err != nil || strings.Contains(prompt, "required") || strings.Contains(prompt, "Упомяни сегодняшнюю тренировку") || !strings.Contains(prompt, "Примеры интонации") {
			t.Fatal(err)
		}
		for _, bad := range []string{"private", "777", "today_rest", "secret", "prior_workout", "missing"} {
			if strings.Contains(string(data), bad) {
				t.Fatal(bad)
			}
		}
	}
	withSession := in
	withSession.Facts = append(withSession.Facts, health.DailyInsightNarrativeFact{ID: "recent_workout", Fresh: true, EditorSummary: "Теннис."})
	prompt, _, err := diaryBrief(withSession).request(&insightRepair{})
	if err != nil || !strings.Contains(prompt, "Упомяни сегодняшнюю тренировку из записи C.") {
		t.Fatal(prompt)
	}
	in.Facts[0].Fresh = false
	if len(diaryBrief(in).Observations) != 0 {
		t.Fatal("history only")
	}
}
