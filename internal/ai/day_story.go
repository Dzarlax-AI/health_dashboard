package ai

import (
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
	if p := in.PreviousCard; p != nil && p.Date == in.Date && len(p.Updated) > 0 {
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
	b.Observations = nil
	clear(b.sources)
	for i, id := range best.ids {
		f := facts[id]
		msg := f.Statement
		switch id {
		case energy, sleep, workout, "today_workout_2":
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
			msg = "В среднем за день в предыдущие пять дней — " + f.DisplayValues[0] + "."
		}
		role := "context"
		if i == 0 {
			role = "lead"
		}
		letter := string(rune('A' + i))
		b.Observations = append(b.Observations, editorNote{Letter: letter, Observation: msg, Role: role, Required: i > 0 && best.ids[0] == "today_energy_path"})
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
	covered := map[string]bool{}
	for _, s := range in.Siblings {
		if s.State == "ready" {
			covered[s.Slot] = true
		}
	}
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
		} else if covered[f.Domain] {
			role = "on_other_card"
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

// A related detail can develop the lead. All other observations remain
// available for checking the wording, scope and chronology.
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

// The suggested headline is editorial guidance only. It is checked against
// the same cited facts as the rest of the text.
func titleGuide(b *editorBrief) string {
	topic := ""
	for _, n := range b.Observations {
		if n.Role != "lead" || len(b.sources[n.Letter]) == 0 {
			continue
		}
		switch b.sources[n.Letter][0] {
		case "recent_workout":
			topic = "Как прошла тренировка"
			if strings.HasPrefix(n.Observation, "Игра в теннис") {
				topic = "🎾 Как прошла игра"
				if strings.Contains(n.Observation, "длилась дольше") && strings.Contains(n.Observation, "пульс при этом был ниже") {
					topic = "🎾 Игра дольше, а пульс ниже"
				}
				if slices.Contains(b.sources["B"], "today_workout_2") {
					topic = "🎾 Две тренировки за день"
				}
			}
		case "today_steps":
			topic = "👟 День в движении"
			for _, other := range b.Observations {
				if other.Role != "context" || !slices.Contains(b.sources[other.Letter], "recent_workout") {
					continue
				}
				if strings.Contains(other.Observation, "За то же время удалось пройти больше") {
					topic = "🚶 За то же время удалось пройти больше"
				}
				if strings.HasPrefix(other.Observation, "Прогулка заняла меньше времени") {
					topic = "🚶 Прогулка короче, а шагов больше"
				}
			}
		case "sleep_recent_four_day_pattern":
			topic = "🌙 Как изменился сон за последние ночи?"
			if strings.Contains(n.Observation, "длиннее") || strings.Contains(n.Observation, "больше") {
				topic = "🌙 В последние ночи сна стало больше"
				if strings.Contains(n.Observation, "полчаса") {
					topic = "🌙 Ещё немного сна"
				}
				for _, detail := range b.Observations {
					if slices.Contains(b.sources[detail.Letter], "sleep_canonical_comparison") && strings.Contains(detail.Observation, "близок к среднему") {
						topic = "🌙 Что изменилось за пару ночей?"
					}
				}
			}
			if strings.Contains(n.Observation, "короче") || strings.Contains(n.Observation, "меньше") {
				topic = "🌙 В последние ночи сна было меньше"
			}
		case "energy_same_hour":
			topic = "🔋 Сколько сил обычно остаётся к этому часу?"
		case "today_energy_path", "energy_authoritative_state":
			topic = "🌆 Как прошёл день?"
			if strings.Contains(n.Observation, "пришлось на вечер") && !strings.Contains(n.Observation, "днём") {
				topic = "🌆 Что изменилось к вечеру?"
			}
		}
		break
	}
	if topic == "" {
		return ""
	}
	return " Начни с заголовка «" + topic + "», если он подтверждён выбранными фактами и не повторяет Previous. Продолжи разговор с читателем. Избегай повторов и канцелярита. Пиши естественно, как в переписке."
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
