package ai

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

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
			case "statistical_term", "editorial_citation", "missing_day_fact", "uncited_number", "unsupported_number", "gender_shorthand", "formal_address", "gender_assumption":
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
		if attempt != 1 || !retry || input.Slot != health.DailyInsightNarrativeOverallSlot || (len(input.Facts) == 1 && input.Facts[0].Meaning == "completed_session_only") {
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
