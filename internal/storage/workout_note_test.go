package storage

import (
	"testing"

	"health-receiver/internal/health"
)

func TestWorkoutNoteMayHoldEarlierValues(t *testing.T) {
	pulse := 138.0
	w := session{name: "Tennis", minutes: 71, pulse: &pulse}
	w.card.Duration = "71 мин"
	in := w.analysisInput("ru")
	note := workoutNote{AIInsightSlotResponse: health.AIInsightSlotResponse{
		Version: health.AIInsightVersion, Slot: "overall", Locale: "ru",
		Insight: &health.AIInsightSection{Text: "Игра заняла 71 минуту, раньше выходило 57–66.", FactIDs: []string{in.Facts[0].ID}},
	}}
	if _, err := health.ValidateAIInsightSlot(in, note.AIInsightSlotResponse); err == nil {
		t.Fatal("an earlier value passed without being listed")
	}
	given := len(in.Facts[0].DisplayValues)
	note.Values = []string{"71 мин", "57 мин", "66 мин"}
	if _, err := health.ValidateAIInsightSlot(in, note.AIInsightSlotResponse); err != nil {
		t.Fatal(err)
	}
	note.Insight.Text = "Темп вышел быстрее обычного, 6:10 мин/км."
	note.Values = []string{"6:10 мин/км"}
	if _, err := health.ValidateAIInsightSlot(in, note.AIInsightSlotResponse); err != nil {
		t.Fatal(err)
	}
	if len(in.Facts[0].DisplayValues) != given {
		t.Fatal("the input of the cache key changed")
	}
}
