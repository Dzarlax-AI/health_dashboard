package ai

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"health-receiver/internal/health"
)

// Combine existing comparisons into a short list of angles. The editor sees
// the selected angle first. Both validators still use the original packet.
func selectDayStory(in health.AIInsightInput, b *editorBrief) bool {
	if in.Locale != "ru" || in.Slot != "overall" {
		return false
	}
	if p := in.PreviousCard; in.Story == nil && p != nil && p.Date == in.Date && len(p.Updated) > 0 {
		return false
	}
	facts := map[string]health.DailyInsightNarrativeFact{}
	for _, f := range in.Facts {
		if f.Fresh {
			facts[f.ID] = f
		}
	}
	type angle struct {
		score int
		ids   []string
	}
	var best angle
	add := func(score int, key string, ids ...string) {
		for _, id := range ids {
			if facts[id].Statement == "" {
				return
			}
		}
		for i, topics := range in.RecentTopics {
			if i >= 3 {
				break
			}
			if slices.Contains(topics, ids[0]) {
				score -= 5 - i
			}
		}
		for i, title := range in.PreviousHeadlines {
			if i >= 3 {
				break
			}
			prev, _, _ := strings.Cut(strings.ToLower(title), "\n")
			if strings.Contains(prev, key) || (key == "ночи" && strings.Contains(prev, "ночей")) {
				score -= 5
				break
			}
		}
		if score > best.score {
			best = angle{score, ids}
		}
	}
	const sleep = "sleep_recent_four_day_pattern"
	const energy = "energy_authoritative_state"
	const morning = "morning_comparison"
	const steps = "today_steps"
	const trend = "activity_recent_steps_trend"
	const peak = "today_load"
	const workout = "recent_workout"
	if in.Story != nil {
		if len(in.Story.IDs) == 0 {
			return false
		}
		for _, id := range in.Story.IDs {
			if facts[id].Statement == "" {
				return false
			}
		}
		best.ids = in.Story.IDs
	} else {
		// Compatibility for inputs without a storage-backed selection.
		if in.DayPart == "evening" {
			// Only a recorded excess is conclusive when part of today may be missing.
			if a, z := facts[steps].DisplayValues, facts[trend].DisplayValues; len(a) == 1 && len(z) == 2 {
				n, e := strconv.Atoi(a[0])
				ref, err := strconv.Atoi(z[0])
				prior, e2 := strconv.Atoi(z[1])
				if e == nil && err == nil && e2 == nil && ref > 0 && prior > 0 && n > max(ref, prior) {
					if strings.HasPrefix(facts[workout].Statement, "Сегодня · Ходьба · ") {
						add(10, "шаг", steps, trend, workout)
					}
					add(10, "шаг", steps, trend)
				}
			}
			if strings.HasPrefix(facts[workout].Statement, "Сегодня · ") {
				if strings.Contains(facts[workout].Statement, ". Сравнение с ") && !strings.HasPrefix(facts[workout].Statement, "Сегодня · Ходьба · ") {
					add(12, "трениров", workout, energy)
				}
				add(9, "трениров", workout, peak)
				if facts["today_workout_2"].Statement != "" {
					add(13, "трениров", workout, "today_workout_2", energy)
				}
			}
			add(7, "это время", "energy_same_hour", energy, morning)
			if facts[morning].Statement == "" && best.score == 0 {
				add(11, "снижался", "today_energy_path", peak)
			}
			if facts["today_energy_path"].EditorSummary == "Recorded energy score decreased during evening" {
				add(7, "запас", "today_energy_path", energy, morning)
			}
			add(6, "запас", "today_energy_path", energy)
			add(5, "запас", energy, morning)
		}
		add(8, "сон", "sleep_phase_reference", "sleep_score_factors", "sleep_canonical_comparison")
		add(7, "восстановлен", "recovery_score_factors", morning, "energy_score_factors")
		add(6, "ночи", sleep, morning)
		add(4, "ночи", sleep, "sleep_canonical_comparison")
		if facts[peak].HasPersonalPattern {
			add(7, "активный час", peak)
		}
		add(3, "активный час", peak, morning)
		if best.score == 0 && facts[peak].Statement != "" && slices.ContainsFunc(in.DomainStates, func(d health.AIInsightDomainState) bool { return d.DataState == "partial" }) {
			best = angle{1, []string{peak}}
		}
		if best.score == 0 {
			return false
		}
	}
	b.Observations = nil
	clear(b.sources)
	for i, id := range best.ids {
		f := facts[id]
		msg := f.Statement
		switch id {
		case energy, sleep, workout, "today_workout_2", "sleep_phase_reference":
			msg = storyWording(f)
		case "energy_same_hour", "today_energy_path", morning:
			if f.EditorSummary != "" {
				msg = comparisonWording(f.EditorSummary)
			}
		case peak:
			if v, ok := strings.CutPrefix(f.EditorSummary, "Highest recorded active energy among completed hours during "); ok {
				part, extra, _ := strings.Cut(v, " ")
				if when := map[string]string{"morning": "утро", "afternoon": "день", "evening": "вечер", "overnight": "ночь"}[part]; when != "" {
					msg = "По записям за сегодня самый активный час пришёлся на " + when + ". " + extra
				}
			}
		case trend:
			if len(f.DisplayValues) == 0 {
				break
			}
			msg = "В среднем за день в предыдущие пять дней — " + f.DisplayValues[0] + "."
		}
		role := "context"
		if i == 0 {
			role = "lead"
		}
		letter := string(rune('A' + i))
		note := editorNote{Letter: letter, Observation: msg, Role: role}
		if i > 0 && best.ids[0] == "today_energy_path" && (in.Story == nil || id == energy) {
			note.RequiredIf = "A"
		}
		b.Observations = append(b.Observations, note)
		b.sources[letter] = []string{id}
	}
	b.setDiaryLimits(in)
	return true
}

// Let the writer explore the same fresh evidence as the verifier. Keep the
// selected lead and the original source IDs, including links for derived facts.
func extendDayLetter(in health.AIInsightInput, b *editorBrief) {
	fresh := map[string]bool{}
	used := map[string]bool{}
	for _, f := range in.Facts {
		fresh[f.ID] = f.Fresh
	}
	for _, ids := range b.sources {
		for _, id := range ids {
			used[id] = true
		}
	}
	// Filtering can leave gaps in the existing citation letters.
	next := len(b.Observations) + 1
	for _, f := range in.Facts {
		if !f.Fresh || used[f.ID] || f.Statement == "" || slices.ContainsFunc(f.EditorLinks, func(id string) bool { return !fresh[id] }) {
			continue
		}
		if in.Story != nil && len(in.Story.IDs) > 0 && !storyBackground(in.Story.Theme, f) {
			continue
		}
		if f.ID == "recent_workout" && !strings.HasPrefix(f.Statement, "Сегодня · ") {
			continue
		}
		msg := storyWording(f)
		if f.EditorSummary != "" && (f.ID == "sleep_canonical_comparison" || f.ID == "today_energy_change" || f.ID == "energy_same_hour" || f.ID == "morning_comparison") {
			msg = comparisonWording(f.EditorSummary)
		}
		if f.Window != "" {
			msg = f.Window + " — " + msg
		}
		role := "background"
		if supportsStory(b, f.ID) {
			role = "context"
		}
		letter := observationLetter(next)
		for _, taken := b.sources[letter]; taken; _, taken = b.sources[letter] {
			next++
			letter = observationLetter(next)
		}
		next++
		b.Observations = append(b.Observations, editorNote{Letter: letter, Observation: msg, Role: role})
		b.sources[letter] = append([]string{f.ID}, f.EditorLinks...)
		used[f.ID] = true
	}
	b.setDiaryLimits(in)
}

func storyWording(f health.DailyInsightNarrativeFact) string {
	msg := strings.TrimPrefix(f.Statement, "EnergyBank: ")
	switch f.ID {
	case "load_coverage":
		return coverageSample.ReplaceAllString(msg, "Among completed hours with recorded active energy,")
	case "sleep_phase_reference":
		return phaseSample.ReplaceAllString(msg, "over comparable nights in the preceding thirty days")
	case "sleep_recorded_comparison":
		// Keep the inclusive period without leaking bookkeeping into the copy.
		return strings.Replace(msg, ", включая эту:", " по сегодняшнюю ночь:", 1)
	case "energy_authoritative_state", "sleep_recent_four_day_pattern":
		if f.EditorSummary != "" {
			return f.EditorSummary
		}
	case "recent_workout", "today_workout_2":
		if strings.HasPrefix(f.EditorSummary, "Игра в теннис ") || strings.HasPrefix(f.EditorSummary, "Прогулка ") {
			return f.EditorSummary
		}
	}
	return msg
}

// Highlight natural connections without hiding the remaining evidence.
func supportsStory(b *editorBrief, id string) bool {
	for _, note := range b.Observations {
		if note.Role != "lead" || len(b.sources[note.Letter]) == 0 {
			continue
		}
		switch b.sources[note.Letter][0] {
		case "recent_workout":
			return id == "energy_authoritative_state" || strings.HasPrefix(id, "today_workout_")
		case "today_steps":
			return id == "recent_workout" || id == "energy_authoritative_state"
		case "sleep_recent_four_day_pattern":
			return id == "sleep_canonical_comparison" || id == "morning_comparison" || id == "energy_authoritative_state"
		case "energy_same_hour", "today_energy_path", "energy_authoritative_state":
			return id == "today_energy_path" || id == "energy_same_hour" || id == "morning_comparison" || id == "energy_authoritative_state" || id == "today_load"
		}
	}
	return false
}

func comparisonWording(s string) string {
	switch s {
	case "Recorded energy score decreased during evening":
		return "Снижение запаса сил пришлось на вечер. Время снижения утром и днём не подтверждено."
	case "Recorded energy score decreased during afternoon; Recorded energy score decreased during evening":
		return "Запас сил снижался и днём, и вечером."
	}
	return diaryWords.Replace(s)
}

// Limit incidental details in the writer's packet only. Keep the original
// evidence and safety checks intact for independent review.
func storyBackground(theme string, f health.DailyInsightNarrativeFact) bool {
	if theme == "" {
		return true
	}
	if f.ID == "today_stress" || f.ID == "stress_coverage" || letterDomain(f) == "stress" {
		return theme == "stress"
	}
	if letterDomain(f) == "energy" || strings.HasPrefix(f.ID, "energy_") || strings.HasPrefix(f.ID, "today_energy_") {
		return theme == "energy" || theme == "change"
	}
	// Workout comparisons can now draw on the same night, morning,
	// movement and history as the other day stories.
	return true
}

// Only omit sampling metadata from the writer's wording. Verification
// still receives the unmodified facts, including counts and denominators.
var coverageSample = regexp.MustCompile(`^Among [0-9]+ completed hours with recorded active energy,`)
var phaseSample = regexp.MustCompile(`over [0-9]+ comparable nights in previous 30 days`)
