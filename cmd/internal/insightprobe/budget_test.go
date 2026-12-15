package insightprobe

import (
	"context"
	"health-receiver/internal/ai"
	"sync"
	"sync/atomic"
	"testing"
)

type writer struct{ ai.Provider }

func (writer) Generate(context.Context, ai.ProviderConfig, ai.GenerationRequest) (ai.GenerationResult, error) {
	return ai.GenerationResult{Text: `{"insight":{"text":"Rejected example","fact_ids":["private"]},"extra":"hidden"}`}, nil
}

type costProbe struct {
	ai.Provider
	count atomic.Int32
}

func (p *costProbe) Generate(context.Context, ai.ProviderConfig, ai.GenerationRequest) (ai.GenerationResult, error) {
	p.count.Add(1)
	return ai.GenerationResult{InputTokens: 100, CachedInputTokens: 30, OutputTokens: 10}, nil
}
func TestConcurrentReservations(t *testing.T) {
	b := &Budget{used: Limit - 226000}
	provider := &costProbe{}
	p := b.Wrap(provider)
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = p.Generate(context.Background(), ai.ProviderConfig{Model: "gpt-6-luna", ReasoningEffort: "medium", MaxOutputTokens: 4096}, ai.GenerationRequest{ResponseSchema: &ai.ResponseSchema{Name: "test"}})
		}()
	}
	wg.Wait()
	used, calls := b.Snapshot()
	if provider.count.Load() != 1 || len(calls) != 1 || used != Limit-226000+1230 {
		t.Fatal(used, calls)
	}
}

func TestBudgetCancelledOrUnknown(t *testing.T) {
	c := ai.ProviderConfig{Model: "gpt-6-luna", ReasoningEffort: "medium", MaxOutputTokens: 4096}
	q := ai.GenerationRequest{ResponseSchema: &ai.ResponseSchema{Name: "test"}}
	b := new(Budget)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := &costProbe{}
	if _, err := b.Wrap(p).Generate(ctx, c, q); err == nil || p.count.Load() != 0 {
		t.Fatal("cancelled call dispatched")
	}
	if _, err := b.Wrap(writer{}).Generate(context.Background(), c, q); err == nil {
		t.Fatal("missing usage")
	}
	if _, err := b.Wrap(p).Generate(context.Background(), c, q); err == nil || p.count.Load() != 0 {
		t.Fatal("unknown usage did not stop run")
	}
}

func TestHydrogenAccounting(t *testing.T) {
	b := new(Budget)
	p := b.Wrap(&costProbe{})
	c := ai.ProviderConfig{Model: "gemini-4-hydrogen", ReasoningEffort: "low", MaxOutputTokens: 4096}
	q := ai.GenerationRequest{ResponseSchema: &ai.ResponseSchema{Name: "today_ai_insight_v2"}}
	if _, e := p.Generate(context.Background(), c, q); e != nil {
		t.Fatal(e)
	}
	q.ResponseSchema.Name = "today_ai_insight_review_v2"
	if _, e := p.Generate(context.Background(), c, q); e == nil {
		t.Fatal("review must be Luna")
	}
	used, calls := b.Snapshot()
	if used != 18225 || len(calls) != 1 {
		t.Fatal(used, calls)
	}
}

func TestTerraSolWriterAccounting(t *testing.T) {
	for model, want := range map[string]int64{"gpt-6.1-terra": 12150, "gpt-6.2-sol": 24300} {
		b := new(Budget)
		p := b.Wrap(&costProbe{})
		c := ai.ProviderConfig{Model: model, ReasoningEffort: "medium", MaxOutputTokens: 4096}
		q := ai.GenerationRequest{ResponseSchema: &ai.ResponseSchema{Name: "today_ai_insight_v2"}}
		if _, err := p.Generate(context.Background(), c, q); err != nil {
			t.Fatal(err)
		}
		q.ResponseSchema.Name = "today_ai_insight_review_v2"
		if _, err := p.Generate(context.Background(), c, q); err == nil {
			t.Fatal("review must be Luna")
		}
		used, calls := b.Snapshot()
		if used != want || len(calls) != 1 {
			t.Fatal(model, used, calls)
		}
	}
}

func TestResumeBudget(t *testing.T) {
	if _, err := ResumeBudget(-1); err == nil {
		t.Fatal("negative usage")
	}
	b, err := ResumeBudget(Limit - 1)
	if err != nil {
		t.Fatal(err)
	}
	p := &costProbe{}
	_, err = b.Wrap(p).Generate(context.Background(), ai.ProviderConfig{Model: "gpt-6.2-sol", ReasoningEffort: "medium", MaxOutputTokens: 2048}, ai.GenerationRequest{ResponseSchema: &ai.ResponseSchema{Name: "today_ai_insight_v2"}})
	if err == nil || p.count.Load() != 0 {
		t.Fatal("prior usage ignored")
	}
}

func TestReadabilityBudgetIsOptIn(t *testing.T) {
	if new(Budget).ceiling() != 15000000 || ReadabilityLimit != 500000000 {
		t.Fatal("incorrect dollar ceiling")
	}
	if _, e := ResumeBudget(Limit); e == nil {
		t.Fatal("default ceiling changed")
	}
	for _, n := range []int64{-1, ReadabilityLimit} {
		if _, e := ResumeReadabilityBudget(n); e == nil {
			t.Fatal(n)
		}
	}
	b, e := ResumeReadabilityBudget(ReadabilityLimit - 1)
	if e != nil {
		t.Fatal(e)
	}
	p := &costProbe{}
	_, e = b.Wrap(p).Generate(context.Background(), ai.ProviderConfig{Model: "gpt-6-luna", ReasoningEffort: "medium", MaxOutputTokens: 4096}, ai.GenerationRequest{ResponseSchema: &ai.ResponseSchema{Name: "test"}})
	if e == nil || p.count.Load() != 0 {
		t.Fatal("reservation exceeded limit")
	}
}

func TestHaikuRejectsLongContextBeforeDispatch(t *testing.T) {
	b, _ := ResumeReadabilityBudget(0)
	p := &costProbe{}
	_, err := b.Wrap(p).Generate(t.Context(), ai.ProviderConfig{Model: "claude-haiku-5-5", ReasoningEffort: "medium", MaxOutputTokens: 4096}, ai.GenerationRequest{UserPayload: make([]byte, 100001), ResponseSchema: &ai.ResponseSchema{Name: "today_ai_insight_v2"}})
	if err == nil || p.count.Load() != 0 {
		t.Fatal("unpriced request dispatched")
	}
}
