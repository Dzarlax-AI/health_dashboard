package health

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The same server-authored content is used by native screens and the catalog.
type WorkoutLink struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Date  string `json:"date"`
}
type WorkoutCard struct {
	ID         string          `json:"id"`
	Date       string          `json:"date"`
	Time       string          `json:"time"`
	Sport      string          `json:"sport"`
	Duration   string          `json:"duration"`
	Metrics    []WorkoutMetric `json:"metrics"`
	Zones      []WorkoutMetric `json:"zones,omitempty"`
	Comparison string          `json:"comparison,omitempty"`
	Analysis   string          `json:"analysis,omitempty"`
}
type WorkoutMetric struct {
	Label string `json:"label"`
	Value string `json:"value"`
}
type WorkoutFeed struct {
	Title    string        `json:"title"`
	Empty    string        `json:"empty"`
	Sessions []WorkoutCard `json:"sessions"`
}
type DayStory struct {
	Title   string       `json:"title"`
	Text    string       `json:"text"`
	Context string       `json:"context,omitempty"`
	AI      bool         `json:"ai"`
	Workout *WorkoutLink `json:"workout,omitempty"`
}

// Keep precautions and provisional states ahead of reviewed prose.
func BuildDayStory(s *DailyInsightSnapshot, b *BriefingResponse, v *InsightVerdict, lang string, reviewed bool) *DayStory {
	if s != nil && v != nil && v.State == "ready" && v.Conclusion != "" {
		return conclusionStory(v, s.WorkoutLink)
	}
	if s == nil || v == nil || v.State != "ready" || v.DayPart != s.DayPart || s.Date == "" {
		return nil
	}
	i := map[string]int{"ru": 1, "sr": 2}[lang]
	story := &DayStory{Title: v.Title, Text: v.Reason, Workout: s.WorkoutLink}
	ordinary := v.Routine && v.ReasonFindingKey == "" && v.Mode == "moderate"
	if ordinary {
		switch s.DayPart {
		case "morning":
			story.Title = [3]string{"How the day is starting", "Как начался день", "Kako počinje dan"}[i]
		case "day":
			story.Title = [3]string{"Since this morning", "Что изменилось с утра", "Šta se promenilo od jutros"}[i]
		case "evening":
			story.Title = [3]string{"Your day so far", "Как прошёл день", "Kako je protekao dan"}[i]
		}
		if s.DayPart == "morning" && b != nil {
			if night := b.SleepDurationComparison; night != nil && night.WakeDate == s.Date && night.Status == SleepComparisonAvailable && night.Finalization == NightFinalFinal && night.DurationMinutes != nil && night.ReferenceMinutes != nil {
				minutes := *night.DurationMinutes
				story.Title = fmt.Sprintf([3]string{"Last night's sleep — %d h %02d min", "Сон за ночь — %d ч %02d мин", "Noćni san — %d h %02d min"}[i], minutes/60, minutes%60)
				ref := *night.ReferenceMinutes
				story.Text = fmt.Sprintf([3]string{"Your usual sleep duration is %d h %02d min.", "Обычно ты спишь %d ч %02d мин.", "Obično spavaš %d h %02d min."}[i], ref/60, ref%60)
			}
		}
		// The ring owns the live value. Older clients may refresh the story
		// separately, so never stamp a transient reserve into its title.
		if story.Text == v.Reason && s.Primary.Observation != "" && !s.Primary.Fallback && s.Primary.State == "insight" {
			story.Text = s.Primary.Observation
		}
	}
	if a := s.AIInsight; reviewed && a != nil && !a.Stale && (a.SourceDate == "" || a.SourceDate == s.Date) && a.Text != "" {
		story.Text = a.Text
		story.AI = true
		if ordinary {
			story.Title = [3]string{"Your day so far", "Как идёт день", "Kako protiče dan"}[i]
			if v.DayPart == "morning" {
				story.Title = [3]string{"Morning recap", "Итоги утра", "Jutarnji pregled"}[i]
			} else if v.DayPart == "evening" {
				story.Title = [3]string{"Evening recap", "Итоги дня", "Pregled dana"}[i]
			}
		}
		if ordinary && (lang != "ru" || slices.Contains(a.FactIDs, "recent_workout")) && story.Workout != nil && story.Workout.Date == s.Date && story.Workout.Label != "" {
			story.Title = story.Workout.Label
			link := *story.Workout
			link.Label = [3]string{"View workout", "Посмотреть тренировку", "Pogledaj trening"}[i]
			story.Workout = &link
		}
		if !ordinary {
			story.Context = v.Reason
		}
	}
	return story
}

var sentenceEnd = regexp.MustCompile(`[.!?…][\s\x{00A0}]+`)

// conclusionStory carries the conclusion of the day. Clients fold everything after
// the second sentence of Text, and the advice comes last, so the rest goes to
// Context, which they always show.
func conclusionStory(v *InsightVerdict, workout *WorkoutLink) *DayStory {
	story := &DayStory{Title: v.Title, Text: v.Reason, Workout: workout}
	if ends := sentenceEnd.FindAllStringIndex(v.Reason, 2); len(ends) == 2 {
		story.Text, story.Context = strings.TrimSpace(v.Reason[:ends[1][1]]), v.Reason[ends[1][1]:]
	}
	return story
}
