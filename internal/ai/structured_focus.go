package ai

import (
	"encoding/json"
	"errors"
	"strings"

	"health-receiver/internal/health"
)

// Structured keeps the selected sources and review evidence unchanged. The
// diagnostic author sees only categorical fields, never the source narratives.
func (s FocusStory) Structured() (FocusStory, error) {
	var packet struct {
		Slot    string           `json:"slot"`
		Locale  string           `json:"locale"`
		Period  string           `json:"period"`
		Ceiling string           `json:"activity_ceiling,omitempty"`
		Partial []string         `json:"incomplete_domains,omitempty"`
		Facts   []map[string]any `json:"facts"`
	}
	packet.Slot, packet.Locale, packet.Period = "overall", "ru", s.input.DayPart
	if s.Topic == "" || packet.Period != "evening" {
		return FocusStory{}, errors.New("expected evening focus")
	}
	if s.brief.Warning != "" {
		packet.Ceiling = s.input.DailyGuidance.ActionMode
	}
	for _, d := range s.input.DomainStates {
		if !s.brief.needsGapLimit(s.input, d) {
			continue
		}
		switch d.Domain {
		case "energy", "sleep", "activity", "recovery":
			packet.Partial = append(packet.Partial, d.Domain)
		}
	}
	for _, note := range s.brief.Observations {
		ids := s.brief.sources[note.Letter]
		if len(ids) == 0 {
			return FocusStory{}, errors.New("missing focus source")
		}
		var item map[string]any
		for _, f := range s.input.Facts {
			if f.ID == ids[0] && f.Fresh {
				item = focusFields(f)
				break
			}
		}
		if item == nil {
			return FocusStory{}, errors.New("unsupported structured source: " + ids[0])
		}
		item["letter"] = note.Letter
		item["required"] = note.Required
		packet.Facts = append(packet.Facts, item)
	}
	if len(packet.Facts) == 0 {
		return FocusStory{}, errors.New("empty focus")
	}
	raw, err := json.Marshal(packet)
	s.brief.structured = raw
	return s, err
}

func focusFields(f health.DailyInsightNarrativeFact) map[string]any {
	v := map[string]any{"day": "today"}
	switch {
	case f.ID == "morning_comparison":
		_, raw, ok := strings.Cut(f.Statement, "{")
		if !ok {
			return nil
		}
		var db struct {
			Yesterday *int   `json:"vs_yesterday"`
			Median    *int   `json:"vs_prior_28_day_median"`
			Prior     *int   `json:"yesterday_vs_day_before"`
			Story     string `json:"story"`
		}
		if json.Unmarshal([]byte("{"+raw), &db) != nil || db.Yesterday == nil && db.Median == nil {
			return nil
		}
		v["metric"] = "morning_recovery"
		for k, n := range map[string]*int{"vs_yesterday": db.Yesterday, "vs_personal_median_28d": db.Median, "yesterday_vs_day_before": db.Prior} {
			if n != nil {
				if *n < -1 || *n > 1 {
					return nil
				}
				v[k] = []string{"lower", "equal", "higher"}[*n+1]
			}
		}
		for phrase, label := range map[string]string{"Today the change was smaller than yesterday.": "smaller", "Today the change was larger than yesterday.": "larger", "Today the change was the same size as yesterday.": "equal"} {
			if strings.Contains(db.Story, phrase) {
				v["absolute_change_vs_previous_change"] = label
			}
		}
	case f.ID == "recent_workout" || strings.HasPrefix(f.ID, "today_workout_") || strings.HasPrefix(f.ID, "prior_workout_"):
		if strings.HasPrefix(f.ID, "prior_workout_") {
			v["day"] = "yesterday"
		}
		v["event"] = "completed_workout"
		name, extra, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(f.EditorSummary, "Completed today: "), "Тренировка — "), ".")
		switch name {
		case "Теннис":
			v["sport"] = "tennis"
		case "Ходьба":
			v["sport"] = "walking"
		default:
			return nil
		}
		switch strings.TrimSpace(extra) {
		case "":
		case "Дольше среднего по трём предыдущим тренировкам этого вида.":
			v["duration_vs_mean_previous_3_same_sport"] = "longer"
		case "Короче среднего по трём предыдущим тренировкам этого вида.":
			v["duration_vs_mean_previous_3_same_sport"] = "shorter"
		default:
			return nil
		}
	case f.ID == "today_load":
		period := strings.TrimPrefix(strings.SplitN(f.EditorSummary, ". ", 2)[0], "Highest recorded active energy among completed hours during ")
		switch period {
		case "morning", "afternoon", "evening", "overnight":
		default:
			return nil
		}
		v["metric"] = "peak_active_energy_hour"
		v["scope"] = "recorded_completed_hours"
		v["period"] = period
	case f.ID == "energy_same_hour":
		v["metric"] = "energy_reserve_now"
		for _, rel := range []string{"above", "below", "equal to"} {
			if f.EditorSummary == "Current energy is "+rel+" the personal median for this time of day." {
				v["vs_same_hour_personal_median_28d"] = strings.TrimSuffix(rel, " to")
			}
		}
		if len(v) < 3 {
			return nil
		}
	case f.ID == "today_energy_change":
		v["metric"] = "energy_reserve_now"
		rel := map[string]string{"Current energy score below morning but more than half the morning level remains": "between_half_and_full", "Current energy score is half the morning level": "half", "Current energy score below half the morning level": "less_than_half", "Current energy score above the recorded morning score": "higher", "Current energy score equals the recorded morning score": "equal"}[f.EditorSummary]
		if rel == "" {
			return nil
		}
		v["vs_morning"] = rel
	default:
		return nil
	}
	return v
}
