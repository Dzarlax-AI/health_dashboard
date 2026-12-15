package ai

import (
	"slices"
	"strings"
	"time"

	"health-receiver/internal/health"
)

// Index existing observation aliases only. A period is not evidence of
// sequence within that period or a causal link between observations.
type storyPeriod struct {
	Period  string   `json:"period"`
	Sources []string `json:"sources"`
}

func storyTimeline(in health.AIInsightInput, b *editorBrief) []storyPeriod {
	if in.Story == nil || len(in.Story.IDs) == 0 {
		return nil
	}
	facts := map[string]health.DailyInsightNarrativeFact{}
	for _, f := range in.Facts {
		if f.Fresh {
			facts[f.ID] = f
		}
	}
	groups := map[string][]string{}
	var days []string
	for _, note := range b.Observations {
		ids := b.sources[note.Letter]
		if len(ids) == 0 {
			continue
		}
		f, ok := facts[ids[0]]
		if !ok {
			continue
		}
		period := ""
		switch {
		case strings.HasPrefix(f.ID, "history_"), strings.HasPrefix(f.ID, "prior_workout_"):
			date := f.Window
			if strings.HasPrefix(f.ID, "prior_workout_") {
				date = strings.TrimPrefix(f.Meaning, "completed session on ")
			}
			if _, e := time.Parse(time.DateOnly, date); e != nil || date >= in.Date {
				continue
			}
			period = date
			if len(groups[date]) == 0 {
				days = append(days, date)
			}
		case f.ID == "sleep_phase_reference" || f.ID == "sleep_score_factors" || f.ID == "sleep_canonical_comparison" || f.ID == "sleep_recorded_architecture":
			period = "Прошлая ночь"
		case f.ID == "morning_comparison" || f.ID == "readiness_current" || f.ID == "recovery_score_factors":
			period = "Утро"
		case f.ID == "recent_workout" || strings.HasPrefix(f.ID, "today_workout_") || f.ID == "today_load" || f.ID == "today_steps" || f.ID == "today_rest" || f.ID == "today_energy_path" || f.ID == "today_stress":
			period = "Сегодня по записям"
		case f.ID == "energy_authoritative_state" || f.ID == "energy_same_hour":
			period = "К этому часу"
		default:
			continue
		}
		groups[period] = append(groups[period], note.Letter)
	}
	slices.Sort(days)
	var out []storyPeriod
	for _, period := range append(days, "Прошлая ночь", "Утро", "Сегодня по записям", "К этому часу") {
		if ids := groups[period]; len(ids) > 0 {
			out = append(out, storyPeriod{period, ids})
		}
	}
	return out
}
