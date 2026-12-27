package ai

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"health-receiver/internal/health"
)

// The observer only receives closed codes and timings. No draft, evidence,
// request ID or raw reviewer response crosses this boundary.
type InsightAttempt struct {
	Number             int
	Reason             string
	AuthorMS, ReviewMS int64
}

// Unsafe or unknown verdicts remain terminal even alongside an editable issue.
type reviewIssue int

const (
	issueStyle reviewIssue = iota
	issueFact
	issueSafety
)

func reviewIssueFor(code string) reviewIssue {
	switch code {
	case "reader_copy_artifact", "unsupported_personalization":
		return issueStyle
	case "unsupported_fact_or_number", "sibling_conflict", "partial_data_overclaim", "incomparable_metrics", "cross_domain_conflict", "confident_causality_or_outcome":
		return issueFact
	default:
		return issueSafety
	}
}

func insightOutcome(result AIInsightSlotResult, err error) (string, bool) {
	if err == nil {
		if result.Insight == nil {
			return "no_added_value", false
		}
		return "ready", false
	}
	var reviewErr *AIInsightReviewError
	if errors.As(err, &reviewErr) {
		return "review_error", false
	}
	var semantic *DailyInsightNarrativeSemanticError
	if !errors.As(err, &semantic) {
		return "provider_error", false
	}
	r := result.Review
	if r == nil {
		var validation *health.AIInsightValidationError
		if errors.As(err, &validation) {
			switch validation.Code {
			case "editorial_quality", "missing_lead", "statistical_term", "editorial_citation", "missing_day_fact", "uncited_number", "unsupported_number", "gender_shorthand", "formal_address", "gender_assumption":
				return "local_" + validation.Code, true
			case "identity_mismatch", "text_bounds", "invalid_stance", "wrong_script", "invisible_format", "draft_markup", "partial_sleep_completion", "missing_fact_ids", "invalid_fact_id", "missing_workout", "missing_domain_fact":
				return "local_" + validation.Code, false
			}
		}
		return "candidate_invalid", false
	}
	if r.Verdict != "reject" || len(r.Categories) == 0 || len(r.Categories) > len(aiInsightSafetyCategories) {
		return "review_invalid", false
	}
	retry := true
	for _, code := range r.Categories {
		if !slices.Contains(aiInsightSafetyCategories, code) {
			return "review_invalid", false
		}
		if reviewIssueFor(code) == issueSafety {
			retry = false
		}
	}
	return strings.Join(r.Categories, ","), retry
}

// Kept only in this call. Never attach the rejected draft to results or logs.
type insightRepair struct {
	editor  *editorBrief
	Reason  string                   `json:"reason"`
	Draft   *health.AIInsightSection `json:"draft"`
	Excerpt string                   `json:"offending_excerpt,omitempty"`
}

func (r *insightRepair) languageOnly() bool {
	return strings.HasPrefix(r.Reason, "local_gender") || r.Reason == "local_formal_address" || r.Reason == "unsupported_personalization"
}

// GenerateTodayInsight keeps the single-attempt API for evaluation and workout
// reviews. Both drafts share the original context, slot lease and evidence.
func GenerateTodayInsight(ctx context.Context, provider Provider, cfg ProviderConfig, input health.AIInsightInput, observe func(InsightAttempt)) (AIInsightSlotResult, error) {
	return generateToday(ctx, provider, cfg, input, observe, &insightRepair{})
}

// GenerateEditedTodayInsight limits only the daily editor. Other slots retain their own contracts.
func GenerateEditedTodayInsight(ctx context.Context, provider Provider, cfg ProviderConfig, input health.AIInsightInput, observe func(InsightAttempt)) (AIInsightSlotResult, error) {
	repair := &insightRepair{}
	if reviewTask(input) == "overall" {
		repair.editor = newEditorBrief(input)
	}
	return generateToday(ctx, provider, cfg, input, observe, repair)
}

func generateToday(ctx context.Context, provider Provider, cfg ProviderConfig, input health.AIInsightInput, observe func(InsightAttempt), repair *insightRepair) (AIInsightSlotResult, error) {
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return AIInsightSlotResult{}, err
		}
		journal := beginJournal(ctx, attempt)
		result, err := generateInsightAttempt(ctx, provider, cfg, input, repair, journal)
		reason, retry := insightOutcome(result, err)
		journal.finish(ctx, reason)
		if observe != nil {
			observe(InsightAttempt{attempt, reason, result.Latency.Milliseconds(), result.ReviewUsage.Latency.Milliseconds()})
		}
		canEdit := input.Slot == health.DailyInsightNarrativeOverallSlot || (input.Locale == "ru" && reason == "local_editorial_quality" && repair.Draft != nil)
		if attempt != 1 || !retry || !canEdit || (len(input.Facts) == 1 && input.Facts[0].Meaning == "completed_session_only") {
			return result, err
		}
		repair.Reason = reason
	}
}

var repairNumber = regexp.MustCompile(`[+−-]?\p{Nd}+(?:[.,]\p{Nd}+)?`)
var insightDigits = regexp.MustCompile(`\p{Nd}+`)

// Grammar edits may re-order sentences but must not change the cited
// observations or drop measurements. Meaning is still independently reviewed.
func (r *insightRepair) retainsEvidence(next *health.AIInsightSection) bool {
	if r.Draft == nil || next == nil {
		return false
	}
	same := func(a, b []string) bool {
		a, b = slices.Clone(a), slices.Clone(b)
		slices.Sort(a)
		slices.Sort(b)
		return slices.Equal(a, b)
	}
	digits := func(s string) []string { return repairNumber.FindAllString(s, -1) }
	return same(r.Draft.FactIDs, next.FactIDs) && same(digits(r.Draft.Text), digits(next.Text)) && same(digits(r.Draft.AlternativeAction), digits(next.AlternativeAction))
}

// Morning readiness is not a live reading of recovery during the day.
var liveRecovery = regexp.MustCompile(`(?i)текущ(ее восстановление|ая оценка восстановления)|восстановление.{0,80}а текущее оценивается|(?:сейчас|теперь|к вечеру|вечером|на данный момент|в данный момент)\s+(у тебя\s+)?(оценка\s+)?восстановлени[ея]|(оценка\s+)?восстановлени[ея]\s+(сейчас|теперь|к вечеру|вечером|на данный момент|в данный момент)`)

var misplacedReserve = regexp.MustCompile(`(?i)(утром|с утра) (ещё |еще |уже )?(оставалось|осталось) (совсем немного|больше половины|меньше половины|половина)[^.!?\n]{0,32}(запаса|сил|энергии)`)

func timingMismatch(in health.AIInsightInput, text string) string {
	// Domain cards can be reused throughout the day and have no day part.
	reusable := in.DayPart == "" && (in.Slot == "recovery" || in.Slot == "energy")
	if !reusable && in.DayPart != "day" && in.DayPart != "evening" && in.DayPart != "afternoon" {
		return ""
	}
	if v := liveRecovery.FindString(text); v != "" {
		return v
	}
	if slices.ContainsFunc(in.Facts, func(f health.DailyInsightNarrativeFact) bool { return f.ID == "energy_authoritative_state" && f.Fresh }) {
		return misplacedReserve.FindString(text)
	}
	return ""
}

// Keep reference windows ("две ночи") and qualitative comparisons
// ("больше половины"), but reject score and step readouts in words.
var spelledReadout = regexp.MustCompile(`(^|[^а-яё])(тысяч[аиу]?|двести|триста|четыреста|(пять|шесть|семь|восемь)десят|(пять|шесть|семь|восемь|девять)сот|двадцать|тридцать|сорок|девяносто|сто)([^а-яё]|$)`)

func editorialDefect(slot, text string) bool {
	return editorialExcerpt(slot, text) != ""
}

var redundantReserve = regexp.MustCompile(`(утром (его |запас |энергии |сил )?(был[оа]? )?(заметно |гораздо )?(выше|больше)|он (заметно )?снизился с утра|за день он заметно снизился|сам запас уже снизился с утра|большая его часть сохраняется)`)

func editorialExcerpt(slot, text string) string {
	if slot == "overall" {
		seen := map[string]bool{}
		for _, line := range strings.Split(text, "\n") {
			norm := strings.Join(strings.FieldsFunc(strings.ToLower(line), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
			if norm == "" {
				continue
			}
			if seen[norm] {
				return line
			}
			seen[norm] = true
			for _, marker := range []string{"проверяющая модель", "по правилам проверки", "в переданных данных", "доступные факты", "не могу утверждать", "в исходных данных", "fact ids", "среди его вкладов", "среди её вкладов", "шаговый итог", "записанная этой ночью длительность", "из перечисленных вкладов", "вклад сна", "личного обычного", "часами записи", "среди часов с доступными данными", "записанная длительность", "картина не выровнялась", "это соседствует с", "это совпало с сегодняшним спадом но не объясняет его", "это один час а не характеристика", "это отдельный показатель", "это другой показатель", "их путать не стоит", "он не описывает всё", "он не описывает все", "это часы а не отдельные эпизоды", "балл не говорит напрямую", "объяснять одно другим нельзя"} {
				if strings.Contains(norm, marker) {
					return line
				}
			}
		}
	}
	if slot == "energy" && insightDigits.MatchString(text) {
		return insightDigits.FindString(text)
	}
	text = strings.ToLower(text)
	if slot == "energy" && (strings.Contains(text, "к вечеру запас") || strings.Contains(text, "к вечеру сил стало меньше")) {
		for _, repeat := range []string{"в вечерние часы", "и вечером"} {
			if strings.Contains(text, repeat) {
				return repeat
			}
		}
	}
	if slot == "energy" && strings.Contains(text, "утреннего запаса") && strings.Contains(text, "остал") {
		if strings.Contains(text, "больше половины") {
			for _, restatement := range []string{"не опустился ниже половины", "заметная часть запаса сохраняется"} {
				if strings.Contains(text, restatement) {
					return restatement
				}
			}
		}
		if phrase := redundantReserve.FindString(text); phrase != "" && !strings.Contains(text, phrase+", чем") && !strings.Contains(text, phrase+" обычного") {
			return phrase
		}
	}
	if slot == "recovery" && strings.Count(text, "утром") >= 3 {
		return "утром"
	}
	if slot == "overall" {
		title, _, _ := strings.Cut(text, "\n")
		if strings.Contains(title, "почему") && strings.Contains(title, "?") {
			return "почему"
		}
	}
	if spelledReadout.MatchString(text) {
		return strings.TrimSpace(spelledReadout.FindString(text))
	}
	for _, f := range []string{"так день сложился", "так что в памяти", "личной середины", "в картине дня", "тренировка ходьбой", "суммарно бодрствования", "в памяти дня", "не видно по одному", "именно сравнение", "интересный контраст", "главная перемена за день", "недавнему среднему", "верхней отметк", "обычного недавнего уровня", "вот и вся разница", "не утверждение о", "разница между средними", "это изменение именно", "это сравнение оценок", "среди завершённых часов", "такая отметка дня", "часть общей картины", "суммарное бодрствование", "недавнего обычного уровня", "запись шагов выше", "включая эту", "данные не позволяют"} {
		if strings.Contains(text, f) {
			return f
		}
	}
	return ""
}

var ambiguousSessionMean = regexp.MustCompile(`(?i)(?:дольше|меньше|короче|больше|выше|ниже)\s*,?\s*(?:чем\s+)?(?:две|три|четыре|пять|двух|тр[её]х|четыр[её]х|пяти)\s+предыдущ(?:ие|их)(?:[[:space:][:punct:]]|$)`)

func storyCopyIssue(in health.AIInsightInput, text string) string {
	if in.Story == nil {
		return ""
	}
	if in.Story.Theme == "activity" {
		title, _, _ := strings.Cut(text, "\n")
		if strings.Contains(strings.ToLower(text), "самый активный час") {
			for _, v := range []string{"утро выделилось", "день выделился", "вечер выделился", "день набрал темп", "день притих"} {
				if strings.Contains(strings.ToLower(title), v) {
					return title
				}
			}
		}
	}
	if strings.Contains(text, "средний пульс был ниже") && strings.Contains(text, "средний пульс не стал выше") {
		return "средний пульс не стал выше"
	}
	for _, f := range in.Facts {
		if f.Fresh && (f.ID == "recent_workout" || strings.HasPrefix(f.ID, "today_workout_")) &&
			(strings.Contains(f.Statement, "Сравнение с средним") || strings.Contains(f.EditorSummary, "в среднем за")) {
			return ambiguousSessionMean.FindString(text)
		}
	}
	return ""
}
