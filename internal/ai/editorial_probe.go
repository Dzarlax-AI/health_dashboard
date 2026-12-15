//go:build insightpilot

package ai

import (
	"context"
	"encoding/json"
	"strings"

	"health-receiver/internal/health"
)

const dayLetter = "Напиши на ты одно личное сообщение об этом вечере. Найди деталь сегодняшнего дня, которую легко упустить. Если вчера была тренировка или сегодня изменилось то, о чём говорили раньше, свяжи два дня по подтверждённым наблюдениям. Покажи смысл через конкретное сравнение. Начни с самой детали. Без цифр, совета по умолчанию и заключительной оговорки. Сохрани существенные предупреждения."
const sportLetter = "Напиши короткий разбор завершённой тренировки. Назови вид занятия. Соедини длительность с тем, чем выделились пульс, дистанция или расход энергии. Выбери два связанных сравнения, когда они есть. Различай прошлое занятие и среднее нескольких. Допустима пара точных цифр, если они помогают понять разницу. Не вычисляй новые числа. Не выводи интенсивность, форму или будущий результат. Без дат и советов."

// GenerateEditorialDraft changes only the writer. Every revision goes through
// the same local checks and an independent review against the original evidence.
func GenerateEditorialDraft(ctx context.Context, p Provider, c ProviderConfig, in health.AIInsightInput, prior *EditorialDraft, variant string) EditorialDraft {
	prompt := dayLetter
	if reviewTask(in) == "completed_session_only" {
		prompt = sportLetter
	}
	repair := &insightRepair{}
	if variant == "letter" {
		prompt, repair.editor = letterContext(in)
	} else if variant == "brief" || variant == "thread" || variant == "evening" {
		if reviewTask(in) == "completed_session_only" {
			prompt = "Что выделяет эту игру или прогулку среди прошлых? Сопоставь длительность и ещё одну интересную деталь, лучше всего пульс или расстояние. Разговорно, как в коротком сообщении. Сразу назови спорт. Когда ориентир средний, прямо скажи «в среднем». Не вычисляй, не оценивай форму и не предсказывай восстановление."
		} else {
			prompt = "Что сегодня изменилось? Выбери один поворот дня, который захочется пересказать. Если уместно, продолжи вчерашнюю историю. Начни с конкретной детали. Покажи, в чём сюрприз, через сравнение с собой. Не добавляй дежурный совет или оговорку. Соблюдай предупреждения."
		}
		prompt += " Без чисел и дат. Не пересказывай список. Не используй слова «показатель», «уровень», «медиана», «занятие того же вида». В fact_ids укажи буквы наблюдений, включая сегодняшнее. Предыдущий текст только для избегания повторов."
		repair.editor = letterBrief(in)
		if variant == "thread" {
			if reviewTask(in) == "completed_session_only" {
				prompt = "Расскажи про эту тренировку так, будто мы обсуждаем её в переписке. Начни с вида спорта. Заметь интересное сочетание двух или трёх деталей — например, что изменилось с прошлой игры, а что осталось прежним. Одна короткая история без цифр. Вместо «ходьба» можно «прогулка». Если сравнение со средним, обязательно сохрани «в среднем». Никаких догадок о форме, интенсивности или самочувствии. Ссылка A в fact_ids."
			} else {
				repair.editor = threadBrief(in)
				prompt = "Напиши мне об одной детали дня. Начни с конкретного события или перемены, продолжи связанным с ней наблюдением. Что изменилось с тех пор? Без вводных, совета, вывода и цифр. Простой русский язык. Не объясняй причины. Утренняя оценка не меняется вечером. «Восстановление» можно сказать просто, без слов «оценка», «показатель» или «уровень». Сохрани границы сравнения и предупреждения. Цитируй буквы выбранных наблюдений в fact_ids."
			}
		}
		if variant == "evening" {
			if reviewTask(in) == "completed_session_only" {
				prompt = "Представь, что тебе задали вопрос «Как прошла моя тренировка по сравнению с прошлыми?» Ответь одной живой репликой, начиная сразу с сути. Например по интонации: «По времени пробежка вышла как обычно, а вот расстояние получилось больше, чем в среднем за прошлые пробежки». Это вымышленный пример. Возьми только факты из A. Назови вид спорта. Для ходьбы говори «прогулка». Выбери одну пару деталей, которые интересно сопоставить. Сохрани «в среднем», если сравнение со средним. Без оценок формы, советов и цифр. В fact_ids только A."
			} else {
				prompt = "Ты пишешь другу вечером. Что в этом дне стоило заметить? Выбери одну маленькую историю. Про вчерашнюю игру и следующее утро, про перемену к вечеру или про то, как изменилась привычная картина. Начни прямо с сути. Пиши так, как говорят вслух. Пример интонации на вымышленных данных: «Ночь выдалась короче обычного. А вот утреннее восстановление впервые за несколько дней подросло». Не копируй пример. Не соединяй несвязанные события. Выбирай только факты с опорой на сегодняшний день. Избегай терминов, клише, цифр, советов, выводов о причинах и повторов прошлого текста. Не заключай, что нагрузку можно повысить. В fact_ids буквы всех нужных фактов."
				if variant == "evening" {
					prompt = "Вечером я открываю приложение. Напиши мне короткую личную заметку о том, что я мог упустить за день. Подбери ДВЕ связанные детали с общей мыслью. Сначала конкретное наблюдение, затем что в нём примечательного на фоне прошлых дней или обычного хода дня. Если вчера был спорт, интересно, как прошло следующее утро. Никаких предположений о причинах, советов, вступлений, отчётных оборотов и цифр. Пиши как в переписке. Не повторяй мысль другими словами. В fact_ids нужны буквы обеих записей, хотя бы одна сегодняшняя."
				}
				repair.editor = eveningLetter(in, variant == "evening")
			}
		}
		if len(repair.editor.Observations) == 0 {
			return EditorialDraft{Status: "no_added_value"}
		}
	}
	result, err := generateInsightAttempt(ctx, letterProvider{p, prompt, prior}, c, in, repair, nil)
	status, _ := insightOutcome(result, err)
	if prior != nil && status == "ready" {
		original := insightRepair{Reason: prior.Status, Draft: prior.Section}
		if original.languageOnly() && (repair.editor == nil || !original.retainsEvidence(repair.editor.draft)) {
			status = "candidate_invalid"
		}
	}
	d := EditorialDraft{Status: status}
	if repair.editor != nil && repair.editor.draft != nil {
		repair.Draft = repair.editor.draft
	}
	if repair.Draft != nil {
		raw, e := json.Marshal(repair.Draft)
		if e != nil || RejectSensitiveMetrics(raw) != nil {
			d.Status = "private"
			return d
		}
		d.Text = repair.Draft.Text
		d.Section = repair.Draft
		if strings.Contains(d.Text, repair.Excerpt) {
			d.Excerpt = repair.Excerpt
		}
	}
	return d
}
func (d EditorialDraft) CanEdit() bool {
	if d.Section == nil || d.Text == "" {
		return false
	}
	for _, reason := range strings.Split(d.Status, ",") {
		switch reason {
		case "local_statistical_term", "local_editorial_citation", "ready", "local_gender_assumption", "local_gender_shorthand", "local_formal_address", "local_unsupported_number", "local_uncited_number", "local_missing_day_fact":
		default:
			if reviewIssueFor(reason) == issueSafety {
				return false
			}
		}
	}
	return true
}

// Choose a connected pair. Keep the full evidence for independent review.
func threadBrief(in health.AIInsightInput) *editorBrief {
	full := diaryBrief(in)
	notes := map[string]editorNote{}
	var yesterday, activity string
	for _, note := range full.Observations {
		id := full.sources[note.Letter][0]
		notes[id] = note
		if strings.HasPrefix(id, "prior_workout_") && strings.HasPrefix(note.Observation, "Вчера.") && (yesterday == "" || id < yesterday) {
			yesterday = id
		}
		if strings.HasPrefix(id, "today_workout_") && (activity == "" || id < activity) {
			activity = id
		}
	}
	first := func(keys ...string) string {
		for _, key := range keys {
			if notes[key].Letter != "" {
				return key
			}
		}
		return ""
	}
	morning := first("morning_comparison", "readiness_current")
	evening := first("today_energy_path", "energy_same_hour", "today_energy_change")
	var keys []string
	switch {
	case yesterday != "" && morning != "":
		keys = []string{yesterday, morning}
	case evening != "" && evening != "today_energy_change" && notes["today_energy_change"].Letter != "" && len(in.PreviousHeadlines) > 0 && strings.Contains(strings.ToLower(in.PreviousHeadlines[len(in.PreviousHeadlines)-1]), "восстанов"):
		keys = []string{evening, "today_energy_change"}
	case morning != "" && evening != "":
		keys = []string{morning, evening}
	case evening != "":
		second := "today_energy_change"
		if second == evening {
			second = ""
		}
		keys = []string{evening, first(second, activity)}
	case activity != "":
		keys = []string{activity, first("today_workout_2", "today_rest")}
	default:
		keys = []string{morning, first("sleep_canonical_comparison", "headline_sleep_total")}
	}
	b := editorHeader(in)
	b.focus = true
	for _, id := range keys {
		n := notes[id]
		if n.Letter == "" || b.sources[n.Letter] != nil {
			continue
		}
		b.sources[n.Letter] = full.sources[n.Letter]
		n.Required = true
		b.Observations = append(b.Observations, n)
	}
	if len(b.Observations) == 0 {
		return letterBrief(in)
	}
	b.setDiaryLimits(in)
	b.structured, _ = json.Marshal(struct {
		*editorBrief
		Previous []string
	}{b, recentCopy(in.PreviousHeadlines)})
	return b
}

// A single peak hour is easy to misread as a whole period. Prefer other
// observations when the diary contains more than one current signal.
