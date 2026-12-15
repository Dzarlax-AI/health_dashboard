package ai

import (
	"context"
	"strings"
	"time"

	"health-receiver/internal/health"
)

// JournalAttempt is a private, owner-scoped record. It must never be sent to
// telemetry or the existing InsightAttempt observer. The author schema currently
// has no title field, so the caller may supply a title at publication time.
type JournalAttempt struct {
	StyleWarning    string        `json:"-"`
	PartialEvidence bool          `json:"-"`
	Excerpt         string        `json:"excerpt,omitempty"`
	Number          int           `json:"number"`
	StartedAt       time.Time     `json:"started_at"`
	Reason          string        `json:"reason"`
	Text            string        `json:"text"`
	Title           string        `json:"title"`
	Action          string        `json:"action"`
	PromptRevision  string        `json:"prompt_revision"`
	ReviewRevision  string        `json:"review_revision"`
	Facts           []JournalFact `json:"facts"`
	Author          JournalStage  `json:"author"`
	Review          JournalStage  `json:"review"`
}

type JournalFact struct {
	ID    string `json:"id"`
	Value string `json:"value"`
}

type JournalStage struct {
	Model        string   `json:"model"`
	Provider     string   `json:"provider"`
	Effort       string   `json:"effort"`
	MS           int64    `json:"ms"`
	InputTokens  int      `json:"input_tokens"`
	OutputTokens int      `json:"output_tokens"`
	CachedTokens int      `json:"cached_tokens"`
	Calls        int      `json:"calls"`
	CostUSD      *float64 `json:"cost_usd,omitempty"`
	Tariff       string   `json:"tariff"`
}

type journalKey struct{}
type journalStartKey struct{}

// WithJournalStart records a pending attempt before contacting the author.
func WithJournalStart(ctx context.Context, fn func(number int, started time.Time)) context.Context {
	return context.WithValue(ctx, journalStartKey{}, fn)
}

// WithInsightJournal is for an authorized, tenant-bound sink only. Each call
// gets its own record, including when the same context is used concurrently.
func WithInsightJournal(ctx context.Context, fn func(JournalAttempt)) context.Context {
	return context.WithValue(ctx, journalKey{}, fn)
}

func beginJournal(ctx context.Context, n int) *JournalAttempt {
	fn, _ := ctx.Value(journalKey{}).(func(JournalAttempt))
	start, _ := ctx.Value(journalStartKey{}).(func(int, time.Time))
	if fn == nil && start == nil {
		return nil
	}
	now := time.Now().UTC()
	if start != nil {
		start(n, now)
	}
	if fn == nil {
		return nil
	}
	return &JournalAttempt{Number: n, StartedAt: now, PromptRevision: AIInsightPromptRevision, ReviewRevision: AIInsightSafetyPromptRevision + "/" + AIInsightReviewFingerprint()[:12], Facts: []JournalFact{}}
}

func (a *JournalAttempt) finish(ctx context.Context, reason string) {
	if a == nil {
		return
	}
	a.Reason = reason
	ctx.Value(journalKey{}).(func(JournalAttempt))(*a)
}

// Use only parsed copy and server-owned citations after editorial aliases
// have been expanded. Never persist arbitrary provider fields or payloads.
func (a *JournalAttempt) candidate(s *health.AIInsightSection, in health.AIInsightInput) {
	if a == nil || s == nil {
		return
	}
	a.PartialEvidence = health.PartialEvidenceFor(in, s.FactIDs)
	a.Text = journalText(s.Text)
	a.Action = journalText(s.AlternativeAction)
	cited := make(map[string]bool)
	for _, id := range s.FactIDs {
		cited[id] = true
	}
	for _, f := range in.Facts {
		if !cited[f.ID] || journalText(f.ID) == "" {
			continue
		}
		value := f.Statement
		if value == "" {
			value = f.EditorSummary
		}
		if value == "" {
			value = strings.Join(f.DisplayValues, ", ")
		}
		a.Facts = append(a.Facts, JournalFact{ID: f.ID, Value: journalText(value)})
		delete(cited, f.ID)
	}
}

func journalText(s string) string {
	if len(s) > 16384 || strings.ContainsRune(s, 0) || SensitiveMetricKey(s) {
		return ""
	}
	return s
}

func journalStage(p Provider, c ProviderConfig, r GenerationResult, err error) JournalStage {
	if p.Descriptor().ID == ProviderOpenAI {
		c = effectiveOpenAIConfig(c)
	}
	s := JournalStage{
		Model: journalText(c.Model), Provider: p.Descriptor().ID, Effort: journalText(c.ReasoningEffort),
		MS: r.Latency.Milliseconds(), Calls: r.Attempts,
		InputTokens: int(r.InputTokens), OutputTokens: int(r.OutputTokens), CachedTokens: int(r.CachedInputTokens),
	}
	if err != nil || s.Calls != 1 || r.InputTokens <= 0 || r.OutputTokens <= 0 || r.CachedInputTokens < 0 || r.CachedInputTokens > r.InputTokens || (r.TotalTokens != 0 && r.TotalTokens != r.InputTokens+r.OutputTokens) {
		return s
	}
	// Snapshot of the experimental cmd/internal/insightprobe rates, USD
	// per million input, cached input and output tokens. Not a billing receipt.
	var input, cached, output float64
	switch {
	case s.Provider == ProviderOpenAI && s.Model == "gpt-6-luna":
		input, cached, output = .10, .01, .50
	case s.Provider == ProviderOpenAI && s.Model == "gpt-6.1-terra":
		input, cached, output = 1, .05, 5
	case s.Provider == ProviderOpenAI && s.Model == "gpt-6.2-sol":
		input, cached, output = 2, .10, 10
	case s.Provider == ProviderGemini && s.Model == "gemini-4-hydrogen":
		input, cached, output = 1.5, .075, 7.5
	default:
		return s
	}
	cost := (float64(r.InputTokens-r.CachedInputTokens)*input + float64(r.CachedInputTokens)*cached + float64(r.OutputTokens)*output) / 1e6
	s.CostUSD = &cost
	s.Tariff = "insightprobe-2026-12-15"
	return s
}

// The author and first edit share a journal attempt and provider route.
func (a *JournalAttempt) recordWriting(u JournalStage) {
	prior := a.Author
	if prior.Calls > 0 {
		u.MS += prior.MS
		u.Calls += prior.Calls
		u.InputTokens += prior.InputTokens
		u.CachedTokens += prior.CachedTokens
		u.OutputTokens += prior.OutputTokens
		if u.CostUSD != nil && prior.CostUSD != nil {
			total := *u.CostUSD + *prior.CostUSD
			u.CostUSD = &total
		} else {
			u.CostUSD = nil
		}
	}
	a.Author = u
}
