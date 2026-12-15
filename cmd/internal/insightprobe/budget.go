package insightprobe

import (
	"context"
	"encoding/json"
	"errors"
	"health-receiver/internal/ai"
	"sync"
	"time"
)

// Units are hundredths of a microdollar at standard rates, rounded up per request.
type Call struct {
	Model                           string
	Stage                           string
	Input, Cached, Output, MS, Cost int64
	Unknown                         bool
}
type Budget struct {
	mu     sync.Mutex
	used   int64
	limit  int64
	halted bool
	calls  []Call
}

const Limit int64 = 15_000_000
const ReadabilityLimit int64 = 500_000_000

type metered struct {
	ai.Provider
	b *Budget
}

func (b *Budget) Wrap(p ai.Provider) ai.Provider { return metered{p, b} }
func (b *Budget) Snapshot() (int64, []Call) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used, append([]Call(nil), b.calls...)
}
func (m metered) Generate(ctx context.Context, c ai.ProviderConfig, q ai.GenerationRequest) (ai.GenerationResult, error) {
	luna := c.Model == "gpt-6-luna" && c.ReasoningEffort == "medium"
	hydrogen := c.Model == "gemini-4-hydrogen" && c.ReasoningEffort == "low" && q.ResponseSchema != nil && q.ResponseSchema.Name == "today_ai_insight_v2"
	writer := q.ResponseSchema != nil && q.ResponseSchema.Name == "today_ai_insight_v2" && c.ReasoningEffort == "medium"
	terra := writer && c.Model == "gpt-6.1-terra"
	sol := writer && c.Model == "gpt-6.2-sol"
	haiku := writer && c.Model == "claude-haiku-5-5" && m.b.limit == ReadabilityLimit
	if (!haiku && !luna && !hydrogen && !terra && !sol) || q.ResponseSchema == nil || c.MaxOutputTokens < 1 || c.MaxOutputTokens > 4096 {
		return ai.GenerationResult{}, errors.New("unexpected pilot configuration")
	}
	schema, err := json.Marshal(q.ResponseSchema)
	if err != nil {
		return ai.GenerationResult{}, err
	}
	// Twice the price in budget units retains half-unit cache pricing.
	input, cached, output := int64(20), int64(2), int64(100)
	switch {
	case terra:
		input, cached, output = 200, 10, 1000
	case sol:
		input, cached, output = 400, 20, 2000
	case hydrogen:
		input, cached, output = 300, 15, 1500
	}
	// The probe only supports the short-context tariff. Bound the
	// request before dispatch, allowing for the message envelope.
	inputBound := int64(len(q.Prompt) + len(q.UserPayload) + len(schema) + 2048)
	if haiku && inputBound > 100_000 {
		return ai.GenerationResult{}, errors.New("long-context tariff not supported by pilot")
	}
	reserve := (inputBound*input + int64(c.MaxOutputTokens)*output + 1) / 2
	b := m.b
	b.mu.Lock()
	if ctx.Err() != nil || b.halted || b.used+reserve > b.ceiling() {
		b.mu.Unlock()
		return ai.GenerationResult{}, errors.New("pilot budget exhausted")
	}
	b.used += reserve
	b.mu.Unlock()
	start := time.Now()
	r, err := m.Provider.Generate(ai.WithSingleAttempt(ctx), c, q)
	call := Call{Model: c.Model, Stage: q.ResponseSchema.Name, MS: time.Since(start).Milliseconds(), Input: int64(r.InputTokens), Cached: int64(r.CachedInputTokens), Output: int64(r.OutputTokens)}
	call.Cost = ((call.Input-call.Cached)*input + call.Cached*cached + call.Output*output + 1) / 2
	if (haiku && call.Input > 100_000) || err != nil || r.Attempts > 1 || call.Input <= 0 || call.Cached < 0 || call.Cached > call.Input || call.Output <= 0 || (r.TotalTokens != 0 && r.TotalTokens != call.Input+call.Output) || call.Cost > reserve {
		call.Unknown = true
		call.Cost = max(reserve, call.Cost)
		err = errors.New("unconfirmed pilot usage")
	}
	b.mu.Lock()
	b.halted = b.halted || call.Unknown
	b.used += call.Cost - reserve
	b.calls = append(b.calls, call)
	b.mu.Unlock()
	return r, err
}

// ResumeBudget carries confirmed usage across a stopped diagnostic process.
func ResumeBudget(used int64) (*Budget, error) {
	if used < 0 || used >= Limit {
		return nil, errors.New("invalid prior usage")
	}
	return &Budget{used: used}, nil
}

func (b *Budget) ceiling() int64 {
	if b.limit == 0 {
		return Limit
	}
	return b.limit
}

// ResumeReadabilityBudget opts a private readability replay into its own
// ceiling. Ordinary probes keep their smaller limit.
func ResumeReadabilityBudget(used int64) (*Budget, error) {
	if used < 0 || used >= ReadabilityLimit {
		return nil, errors.New("invalid prior readability usage")
	}
	return &Budget{limit: ReadabilityLimit, used: used}, nil
}
