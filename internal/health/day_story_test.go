package health

import (
	"strings"
	"testing"
)

func TestBuildDayStory(t *testing.T) {
	morning := 90
	s := &DailyInsightSnapshot{Date: "2026-01-05", DayPart: "evening", AIInsight: &DailyInsightAIInsight{Text: "Reviewed story."}}
	b := &BriefingResponse{Date: s.Date, EnergyBank: &EnergyBank{Current: 0, MorningLevel: &morning}}
	v := &InsightVerdict{State: "ready", Mode: "moderate", Routine: true, DayPart: s.DayPart, Title: "Routine", Reason: "Usual"}
	get := func() *DayStory { return BuildDayStory(s, b, v, "ru", true) }
	if a := get(); a == nil || !a.AI || a.Text != s.AIInsight.Text || !strings.Contains(a.Title, "— 0 из 100") {
		t.Fatal(a)
	}
	s.AIInsight.Stale = true
	if a := get(); a.AI || !strings.Contains(a.Text, "90") {
		t.Fatal(a)
	}
	b.EnergyBank.Availability = "preliminary"
	if a := get(); strings.Contains(a.Text, "90") {
		t.Fatal(a)
	}
	s.AIInsight.Stale = false
	v.Mode = "rest"
	if a := get(); a.Title != v.Title || a.Context != v.Reason {
		t.Fatal(a)
	}
	v.DayPart = "morning"
	if get() != nil {
		t.Fatal("day part mismatch")
	}
	v.DayPart = s.DayPart
	s.DayPart, v.DayPart, v.Mode = "morning", "morning", "moderate"
	duration, reference := 450, 410
	b.SleepDurationComparison = &SleepDurationComparison{WakeDate: s.Date, Finalization: NightFinalFinal, Status: SleepComparisonAvailable, DurationMinutes: &duration, ReferenceMinutes: &reference}
	if a := get(); !strings.Contains(a.Title, "7 ч 30 мин") {
		t.Fatal(a)
	}
	b.SleepDurationComparison.Finalization = NightFinalProvisional
	if a := get(); strings.Contains(a.Title, "7 ч 30 мин") {
		t.Fatal(a)
	}
	v.State = "night"
	if get() != nil {
		t.Fatal("night")
	}
}

func TestIndependentWorkoutLink(t *testing.T) {
	s := &DailyInsightSnapshot{Date: "2026-10-10", DayPart: "evening", AIInsight: &DailyInsightAIInsight{Text: "Про сон.", FactIDs: []string{"sleep"}}, WorkoutLink: &WorkoutLink{Label: "Теннис", Date: "2026-10-10", ID: "session"}}
	story := BuildDayStory(s, &BriefingResponse{}, &InsightVerdict{State: "ready", DayPart: "evening", Routine: true, Mode: "moderate"}, "ru", true)
	if story.Title == "Теннис" || story.Workout == nil || story.Workout.ID != "session" {
		t.Fatal(story)
	}
}
