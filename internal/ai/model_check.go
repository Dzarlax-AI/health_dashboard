package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	sdk "github.com/Dzarlax-AI/go-ai"
	"github.com/Dzarlax-AI/go-ai/models"
)

// Stable outcomes of a model check. The Admin UI translates them, so a value
// never changes its meaning.
const (
	CheckOK           = "ok"
	CheckNoKey        = "no_key"
	CheckInvalidModel = "invalid_model"
	CheckUnauthorized = "unauthorized"
	CheckNotFound     = "not_found"
	CheckRateLimited  = "rate_limited"
	CheckRefused      = "refused"
	CheckTruncated    = "truncated"
	CheckSchema       = "schema"
	CheckUnavailable  = "unavailable"
	CheckTimeout      = "timeout"
	CheckBadAnswer    = "bad_answer"
)

const (
	CheckTimeoutLimit = 60 * time.Second
	// Reasoning models spend output tokens before the visible answer.
	checkMaxOutputTokens = 2000
)

// CheckResult carries no provider text: not the answer, not an error body.
type CheckResult struct {
	Reason       string
	Latency      time.Duration
	InputTokens  int64
	OutputTokens int64
	// CostUSD is nil when the tariff or the usage is unknown.
	CostUSD *float64
}

// CheckModel sends one tiny structured request with invented content, so that
// no health data leaves the installation before the owner activates a model.
// The adapters' own HTTP retries are off: one check is at most one generation.
func CheckModel(ctx context.Context, provider Provider, cfg ProviderConfig) CheckResult {
	ctx, cancel := context.WithTimeout(WithSingleAttempt(ctx), CheckTimeoutLimit)
	defer cancel()
	cfg.MaxOutputTokens = checkMaxOutputTokens
	start := time.Now()
	res, err := provider.Generate(ctx, cfg, GenerationRequest{
		Prompt:      `This is a connection test with invented content. Answer in JSON with the field "answer" set to the word "ready".`,
		UserPayload: []byte(`{"note":"Connection test. No personal data."}`),
		Language:    "en",
		ResponseSchema: &ResponseSchema{Name: "connection_check", Schema: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{"answer": map[string]any{"type": "string"}},
			"required":             []string{"answer"},
			"additionalProperties": false,
		}},
	})
	out := CheckResult{Latency: time.Since(start), InputTokens: res.InputTokens, OutputTokens: res.OutputTokens}
	if cost, _, ok := estimateCost(provider.Descriptor().ID, cfg.Model, res); ok {
		out.CostUSD = &cost
	}
	switch {
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		out.Reason = CheckTimeout
	case err != nil:
		out.Reason = checkFailureReason(err)
	default:
		out.Reason = checkAnswerReason(res.Text)
	}
	return out
}

func checkAnswerReason(text string) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(strings.TrimSpace(text)), &fields) != nil {
		return CheckBadAnswer
	}
	var answer *string
	if json.Unmarshal(fields["answer"], &answer) != nil || answer == nil {
		return CheckSchema
	}
	if strings.TrimSpace(*answer) == "" {
		return CheckBadAnswer
	}
	return CheckOK
}

func checkFailureReason(err error) string {
	switch {
	case errors.Is(err, ErrRefused):
		return CheckRefused
	case errors.Is(err, ErrSchemaEnforcement):
		return CheckSchema
	case errors.Is(err, ErrTruncated):
		return CheckTruncated
	case errors.Is(err, ErrIncomplete), errors.Is(err, errUnreadableAnswer):
		return CheckBadAnswer
	}
	var native *httpStatusError
	if errors.As(err, &native) {
		if native.badKey {
			return CheckUnauthorized
		}
		return statusReason(native.status)
	}
	var upstream *sdk.Error
	if errors.As(err, &upstream) {
		switch upstream.Kind {
		case "http":
			switch upstream.Code {
			case sdk.CodeAuth, sdk.CodePermission:
				return CheckUnauthorized
			case sdk.CodeNotFound:
				return CheckNotFound
			case sdk.CodeRateLimit, sdk.CodeQuota:
				return CheckRateLimited
			case sdk.CodeContentPolicy:
				return CheckRefused
			case sdk.CodeInvalidSchema:
				return CheckSchema
			case sdk.CodeTimeout:
				return CheckTimeout
			}
			return statusReason(upstream.StatusCode)
		case "timeout":
			return CheckTimeout
		case "invalid_response", "invalid_json", "response_too_large":
			return CheckBadAnswer
		case "invalid_schema", "unsupported":
			return CheckSchema
		case "configuration":
			// The key is present, so the adapter rejected the model ID.
			return CheckInvalidModel
		}
	}
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return CheckBadAnswer
	}
	var network net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout() {
		return CheckTimeout
	}
	return CheckUnavailable
}

func statusReason(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return CheckUnauthorized
	case http.StatusNotFound:
		return CheckNotFound
	case http.StatusPaymentRequired, http.StatusTooManyRequests:
		return CheckRateLimited
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return CheckTimeout
	}
	return CheckUnavailable
}

// ReasoningOptions is what the Admin UI offers for a model. A model without
// catalogued levels keeps every level that validation accepts for its provider.
func ReasoningOptions(provider, model string) []string {
	if info, ok := models.Lookup(provider, model); ok && len(info.Efforts) > 0 {
		return ReasoningEffortsFor(provider, model)
	}
	p, err := GetProvider(provider)
	if err != nil || !p.Descriptor().SupportsReasoning {
		return nil
	}
	out := []string{ReasoningDefault}
	for _, effort := range p.Descriptor().ReasoningEfforts {
		if !slices.Contains(out, effort) && ValidReasoningEffortForProviderModel(provider, model, effort) {
			out = append(out, effort)
		}
	}
	return out
}

var nonTextModelMarks = []string{"embedding", "image", "audio", "tts", "whisper", "realtime", "moderation", "transcribe", "gemini-decision"}

// LooksLikeTextModel hides obvious non-text models from the Admin list by name.
// It is cosmetic: it neither validates nor blocks a model ID, and a check is
// what tells whether a model really answers.
func LooksLikeTextModel(model string) bool {
	model = strings.ToLower(model)
	return !slices.ContainsFunc(nonTextModelMarks, func(mark string) bool { return strings.Contains(model, mark) })
}
