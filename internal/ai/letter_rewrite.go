package ai

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"health-receiver/internal/health"
)

// UncheckedDraft is private diagnostic output. It has no publication receipt.
type UncheckedDraft struct {
	Text  string       `json:"text"`
	Usage JournalStage `json:"usage"`
}

const rewritePrompt = `Ты бережный редактор личной заметки. Прочитай original целиком. Если текст точный, естественный и его интересно читать, верни original дословно в insight.text, включая заголовок, абзацы и пунктуацию. Ссылки на факты проверь в любом случае. При замечании к предыдущей редакции исправь его.

Если правка нужна, измени только проблемные места. Сохрани голос автора и каждую подтверждённую подробность, которая добавляет смысл: с чем сравниваем, насколько заметна разница, что изменилось по ходу дня, что выделяется в тренировке, как ночь и утро дополняют картину. Сохрани и второй сюжет, если он раскрывает день. Не сокращай ради краткости. Удаляй только пустые повторы и неподтверждённые выводы. Переводи технические обороты на разговорный русский. Заголовок с одним эмодзи, пустая строка, затем рассказ.

Только observations служат источниками. Черновик и история заголовков могут ошибаться. Сохраняй направление сравнения и период, различай среднее за несколько занятий и каждое занятие. Пик за один час не описывает весь период. Учитывай limits. При неполных данных ограничь сравнение тем, что записано, или опусти спорное утверждение. Сопоставляй события без догадок о причинах и чувствах. Не добавляй советы. Не добавляй цифр. Не переноси числа из технических пояснений, размеры выборок и проценты в текст. Говори «обычно» вместо статистических терминов. Ссылки на факты пересобери по итоговому тексту, соблюдай required_if_cited. Если нет подтверждённого сюжета, верни insight:null.`

// GenerateEditedLetter is opt-in. Only the edited candidate goes through
// the standard validation, repair and independent review chain.
func GenerateEditedLetter(ctx context.Context, p Provider, c ProviderConfig, in health.AIInsightInput) (UncheckedDraft, AIInsightSlotResult, error) {
	return editedLetter(ctx, p, c, in, nil, false)
}

// GenerateReviewedLetter keeps the unchecked draft private. Include its cost
// in the first writing stage of the existing owner journal.
func GenerateReviewedLetter(ctx context.Context, p Provider, c ProviderConfig, in health.AIInsightInput, observe func(InsightAttempt)) (AIInsightSlotResult, error) {
	if in.Locale != "ru" || in.Slot != "overall" || reviewTask(in) == "completed_session_only" {
		return GenerateLetter(ctx, p, c, in, observe)
	}
	_, result, err := editedLetter(WithSingleAttempt(ctx), p, c, in, observe, true)
	return result, err
}

func editedLetter(ctx context.Context, p Provider, c ProviderConfig, in health.AIInsightInput, observe func(InsightAttempt), aggregate bool) (UncheckedDraft, AIInsightSlotResult, error) {
	var draft UncheckedDraft
	var empty AIInsightSlotResult
	if in.Locale != "ru" || in.Slot != "overall" || in.Version != health.AIInsightInputVersion || reviewTask(in) == "completed_session_only" || len(in.Facts) == 0 {
		return draft, empty, errors.New("expected Russian day story")
	}
	prompt, b := letterContext(in)
	if b.alreadyCovered || len(b.Observations) == 0 {
		return draft, empty, nil
	}
	_, payload, err := b.request(&insightRepair{editor: b})
	if err != nil || RejectSensitiveMetrics(payload) != nil {
		return draft, empty, errors.New("invalid story packet")
	}
	if c.MaxOutputTokens <= 0 {
		c.MaxOutputTokens = DailyInsightMaxTokens
	}
	c.MaxOutputTokens = min(c.MaxOutputTokens, TodayWriterMaxTokens)
	raw, err := (letterProvider{Provider: p, prompt: prompt}).Generate(ctx, c, GenerationRequest{UserPayload: payload, Language: in.Locale, ResponseSchema: aiInsightResponseSchema})
	draft.Usage = journalStage(p, c, raw, err)
	if err != nil {
		return draft, empty, err
	}
	var v health.AIInsightSlotResponse
	if json.Unmarshal([]byte(raw.Text), &v) != nil || v.Version != health.AIInsightVersion || v.Locale != in.Locale || v.Slot != in.Slot {
		return draft, empty, errors.New("invalid author response")
	}
	if v.Insight == nil {
		return draft, empty, nil
	}
	draft.Text = journalText(v.Insight.Text)
	if strings.TrimSpace(draft.Text) == "" || len([]rune(draft.Text)) > 4000 || RejectSensitiveMetrics([]byte(draft.Text)) != nil {
		return UncheckedDraft{Usage: draft.Usage}, empty, errors.New("invalid author draft")
	}
	b.structured, err = json.Marshal(struct {
		Context  json.RawMessage `json:"context"`
		Original string          `json:"original"`
	}{payload, draft.Text})
	if err != nil {
		return draft, empty, err
	}
	if sink, ok := ctx.Value(journalKey{}).(func(JournalAttempt)); ok && aggregate {
		ctx = WithInsightJournal(ctx, func(a JournalAttempt) {
			if a.Number == 1 {
				u := draft.Usage
				a.Author.MS += u.MS
				a.Author.Calls += u.Calls
				a.Author.InputTokens += u.InputTokens
				a.Author.CachedTokens += u.CachedTokens
				a.Author.OutputTokens += u.OutputTokens
				if a.Author.CostUSD != nil && u.CostUSD != nil {
					total := *a.Author.CostUSD + *u.CostUSD
					a.Author.CostUSD = &total
				} else {
					a.Author.CostUSD = nil
				}
			}
			sink(a)
		})
	}
	result, err := finishLetter(ctx, p, c, in, observe, rewritePrompt, b)
	return draft, result, err
}
