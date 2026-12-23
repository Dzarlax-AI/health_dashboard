package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	sdk "github.com/Dzarlax-AI/go-ai"
	"github.com/Dzarlax-AI/go-ai/providers/anthropic"
	"github.com/Dzarlax-AI/go-ai/providers/deepseek"
	"github.com/Dzarlax-AI/go-ai/providers/gemini"
	"github.com/Dzarlax-AI/go-ai/providers/openai"
	"github.com/Dzarlax-AI/go-ai/providers/openrouter"
	"github.com/Dzarlax-AI/go-ai/providers/xai"
)

// Preserve Health's wire options that go-ai does not expose.
// One transport belongs to a single generation, including its bounded retries.
type healthTransport struct {
	client                      *http.Client
	provider, model, schemaName string
	attempts                    int
}

func (t *healthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	if t.provider == ProviderOpenAI {
		var body map[string]any
		if err = json.Unmarshal(raw, &body); err != nil {
			return nil, err
		}
		text, _ := body["text"].(map[string]any)
		if format, ok := text["format"].(map[string]any); ok {
			format["name"] = t.schemaName
		}
		if supportsOpenAIVerbosity(t.model) {
			if text == nil {
				text = map[string]any{}
				body["text"] = text
			}
			text["verbosity"] = "low"
		}
		raw, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	client := *t.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, n, _, err := doRequestWithRetry(req.Context(), &client, func() (*http.Request, error) {
		r := req.Clone(req.Context())
		r.Body = io.NopCloser(bytes.NewReader(raw))
		r.ContentLength = int64(len(raw))
		r.GetBody = nil
		return r, nil
	})
	t.attempts = n
	return resp, err
}

func generateShared(ctx context.Context, id string, client *http.Client, base string, c ProviderConfig, q GenerationRequest) (GenerationResult, error) {
	var out GenerationResult
	if err := RejectSensitiveMetrics(q.UserPayload); err != nil {
		return out, err
	}
	if c.APIKey == "" || strings.TrimSpace(c.Model) == "" {
		return out, errors.New("missing API key or model")
	}
	if c.MaxOutputTokens <= 0 {
		c.MaxOutputTokens = DefaultMaxOutputTokens
	}
	lang := langNames[q.Language]
	if lang == "" {
		lang = "English"
	}
	tr := &healthTransport{client: client, provider: id, model: c.Model}
	cfg := sdk.Config{APIKey: c.APIKey, BaseURL: base, HTTPClient: &http.Client{Transport: tr, Timeout: client.Timeout}}
	var provider sdk.Provider
	switch id {
	case ProviderOpenAI:
		provider = openai.New(cfg)
	case ProviderGemini:
		provider = gemini.New(cfg)
	case ProviderAnthropic:
		provider = anthropic.New(cfg)
	case ProviderXAI:
		provider = xai.New(cfg)
	case ProviderDeepSeek:
		provider = deepseek.New(cfg)
	case ProviderOpenRouter:
		provider = openrouter.New(cfg)
	default:
		return out, errors.New("unknown provider")
	}
	r := sdk.Request{Instructions: q.Prompt + "\n\nRESPONSE LANGUAGE: Write natural-language prose in " + lang + ". Preserve JSON property names and enum values required by the schema, evidence IDs, and exact numeric forms from the input.", Prompt: "Use only dates present in the supplied data; never infer a date from server time.\n\nHealth context (JSON):\n\n" + string(q.UserPayload), MaxOutputTokens: &c.MaxOutputTokens, Model: c.Model}
	if q.ResponseSchema != nil {
		tr.schemaName = q.ResponseSchema.Name
		raw, err := json.Marshal(q.ResponseSchema.Schema)
		if err != nil {
			return out, err
		}
		r.Schema = raw
	}
	if c.ReasoningEffort != "" && c.ReasoningEffort != ReasoningDefault {
		r.Reasoning = &sdk.Reasoning{Effort: sdk.Effort(c.ReasoningEffort)}
	}
	start := time.Now()
	res, err := provider.Generate(ctx, r)
	out.Latency = time.Since(start)
	out.Attempts = tr.attempts
	out.FinishReason = res.FinishReason
	out.RequestID = res.RequestID
	count := func(n *int) int64 {
		if n == nil {
			return 0
		}
		return int64(*n)
	}
	out.InputTokens = count(res.Usage.InputTokens)
	out.OutputTokens = count(res.Usage.OutputTokens)
	out.TotalTokens = count(res.Usage.TotalTokens)
	out.CachedInputTokens = count(res.Usage.CachedInputTokens)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		var e *sdk.Error
		if errors.As(err, &e) && e.Kind == "invalid_response" {
			return out, fmt.Errorf("unmarshal response: %w", err)
		}
		return out, err
	}
	if res.Status == sdk.Refusal {
		return out, ErrRefused
	}
	if res.Status != sdk.Complete || strings.TrimSpace(res.Text) == "" || len(res.ToolCalls) > 0 {
		return out, incompleteFailure(res)
	}
	out.Text = res.Text
	return out, nil
}
