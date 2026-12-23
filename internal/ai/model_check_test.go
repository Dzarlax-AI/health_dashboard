package ai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	sdk "github.com/Dzarlax-AI/go-ai"
)

type scriptedProvider struct {
	result GenerationResult
	err    error
	seen   *GenerationRequest
}

func (scriptedProvider) Descriptor() ProviderDescriptor {
	return ProviderDescriptor{ID: ProviderOpenAI}
}
func (scriptedProvider) ListModels(context.Context, string) ([]Model, error) { return nil, nil }
func (p scriptedProvider) Generate(ctx context.Context, c ProviderConfig, q GenerationRequest) (GenerationResult, error) {
	if _, bounded := ctx.Deadline(); !bounded || httpAttempts(ctx) != 1 || c.MaxOutputTokens != checkMaxOutputTokens {
		return GenerationResult{}, errors.New("unbounded check")
	}
	if p.seen != nil {
		*p.seen = q
	}
	return p.result, p.err
}

func TestCheckModelReasons(t *testing.T) {
	upstream := func(kind, code string, status int) error {
		e := sdk.NewError("openai", kind, nil)
		e.Code, e.StatusCode = code, status
		return fmt.Errorf("wrapped: %w", e)
	}
	for _, tc := range []struct {
		text string
		err  error
		want string
	}{
		{text: `{"answer":"ready"}`, want: CheckOK},
		{text: `ready`, want: CheckBadAnswer},
		{text: `{"answer":" "}`, want: CheckBadAnswer},
		{text: `{"other":"x"}`, want: CheckSchema},
		{text: `{"answer":1}`, want: CheckSchema},
		{err: upstream("http", sdk.CodeAuth, 401), want: CheckUnauthorized},
		{err: upstream("http", sdk.CodePermission, 403), want: CheckUnauthorized},
		{err: upstream("http", sdk.CodeNotFound, 404), want: CheckNotFound},
		{err: upstream("http", sdk.CodeRateLimit, 429), want: CheckRateLimited},
		{err: upstream("http", sdk.CodeQuota, 402), want: CheckRateLimited},
		{err: upstream("http", sdk.CodeContentPolicy, 400), want: CheckRefused},
		{err: upstream("http", sdk.CodeInvalidSchema, 400), want: CheckSchema},
		{err: upstream("http", sdk.CodeInvalidRequest, 400), want: CheckUnavailable},
		{err: upstream("http", sdk.CodeServer, 500), want: CheckUnavailable},
		{err: upstream("http", "", 504), want: CheckTimeout},
		{err: upstream("timeout", "", 0), want: CheckTimeout},
		{err: upstream("transport", "", 0), want: CheckUnavailable},
		{err: upstream("invalid_response", "", 0), want: CheckBadAnswer},
		{err: upstream("configuration", "", 0), want: CheckInvalidModel},
		{err: context.DeadlineExceeded, want: CheckTimeout},
		{err: ErrRefused, want: CheckRefused},
		{err: incompleteFailure(sdk.Response{IncompleteReason: sdk.IncompleteMaxOutputTokens}), want: CheckTruncated},
		{err: incompleteFailure(sdk.Response{FinishReason: "schema_enforcement_failed"}), want: CheckSchema},
		{err: incompleteFailure(sdk.Response{}), want: CheckBadAnswer},
		{err: errors.New("anything else"), want: CheckUnavailable},
	} {
		var seen GenerationRequest
		got := CheckModel(context.Background(), scriptedProvider{result: GenerationResult{Text: tc.text}, err: tc.err, seen: &seen},
			ProviderConfig{APIKey: "k", Model: "gpt-6-luna"})
		if got.Reason != tc.want {
			t.Errorf("text=%q err=%v: reason %q, want %q", tc.text, tc.err, got.Reason, tc.want)
		}
		if seen.ResponseSchema == nil || RejectSensitiveMetrics(seen.UserPayload) != nil {
			t.Fatalf("request: %+v", seen)
		}
	}
}

func TestCheckModelCost(t *testing.T) {
	provider := scriptedProvider{result: GenerationResult{Text: `{"answer":"ready"}`, InputTokens: 100, OutputTokens: 10}}
	got := CheckModel(context.Background(), provider, ProviderConfig{APIKey: "k", Model: "gpt-6-luna"})
	if got.CostUSD == nil || *got.CostUSD != (100*.10+10*.50)/1e6 || got.InputTokens != 100 || got.OutputTokens != 10 {
		t.Fatalf("result: %+v", got)
	}
	if got := CheckModel(context.Background(), provider, ProviderConfig{APIKey: "k", Model: "unknown"}); got.CostUSD != nil {
		t.Fatal("priced an unknown model")
	}
}

// The real adapters must surface errors that classify, without a second request.
func TestCheckModelThroughAdapters(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{401, `{"error":{"code":"invalid_api_key"}}`, CheckUnauthorized},
		{404, `{}`, CheckNotFound},
		{429, `{}`, CheckRateLimited},
		{503, `{}`, CheckUnavailable},
	} {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		for _, provider := range []Provider{NewOpenAIProvider(server.Client(), server.URL), newCatalogProvider(ProviderDeepSeek, server.Client(), server.URL)} {
			calls = 0
			got := CheckModel(context.Background(), provider, ProviderConfig{APIKey: "k", Model: "gpt-6-luna", ReasoningEffort: ReasoningDefault})
			if got.Reason != tc.want || calls != 1 {
				t.Errorf("%s status %d: reason %q calls %d", provider.Descriptor().ID, tc.status, got.Reason, calls)
			}
		}
		server.Close()
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCheckModelNativeGemini(t *testing.T) {
	original := geminiClient.Transport
	t.Cleanup(func() { geminiClient.Transport = original })
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{200, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"{\"answer\":\"ready\"}"}]}}]}`, CheckOK},
		{200, `{"candidates":[{"finishReason":"MAX_TOKENS"}]}`, CheckTruncated},
		{200, `{"candidates":[{"finishReason":"SAFETY"}]}`, CheckRefused},
		{200, `{}`, CheckBadAnswer},
		{200, `<html>`, CheckBadAnswer},
		{400, `{"error":{"details":[{"reason":"API_KEY_INVALID"}]}}`, CheckUnauthorized},
		{400, `{}`, CheckUnavailable},
		{404, `{}`, CheckNotFound},
	} {
		geminiClient.Transport = roundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tc.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})
		got := CheckModel(context.Background(), GeminiProvider{}, ProviderConfig{APIKey: "k", Model: "gemini-4-hydrogen"})
		if got.Reason != tc.want {
			t.Errorf("%d %s: reason %q, want %q", tc.status, tc.body, got.Reason, tc.want)
		}
	}
}

func TestReasoningOptionsAndTextModels(t *testing.T) {
	for _, provider := range []string{ProviderOpenAI, ProviderAnthropic} {
		got := ReasoningOptions(provider, "uncatalogued-model")
		if got[0] != ReasoningDefault || !slices.Contains(got, "medium") {
			t.Errorf("%s: %v", provider, got)
		}
	}
	if got := ReasoningOptions(ProviderXAI, "uncatalogued-model"); !slices.Equal(got, []string{ReasoningDefault}) {
		t.Errorf("xai: %v", got)
	}
	for _, effort := range ReasoningOptions(ProviderGemini, "gemini-3-unknown") {
		if !ValidReasoningEffortForProviderModel(ProviderGemini, "gemini-3-unknown", effort) {
			t.Errorf("offered invalid %q", effort)
		}
	}
	for _, model := range []string{"text-embedding-3", "gpt-image-1", "gpt-audio", "tts-1", "whisper-1", "gpt-realtime", "omni-moderation", "gpt-6-transcribe", "gemini-decision-1"} {
		if LooksLikeTextModel(model) {
			t.Errorf("%s listed", model)
		}
	}
	if !LooksLikeTextModel("gpt-6-luna") {
		t.Error("text model hidden")
	}
}
