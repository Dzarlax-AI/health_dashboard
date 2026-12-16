package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"time"
)

const ProviderAnthropic = "anthropic"

var claudeModelID = regexp.MustCompile("^claude-[a-zA-Z0-9][a-zA-Z0-9_.-]{0,112}$")

func ValidClaudeModel(model string) bool { return claudeModelID.MatchString(model) }

type claudeProvider struct{ client *http.Client }

func init() {
	RegisterProvider(claudeProvider{client: &http.Client{
		Timeout:       defaultOpenAITimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}})
}

func (claudeProvider) Descriptor() ProviderDescriptor {
	return ProviderDescriptor{ID: ProviderAnthropic, DisplayName: "Claude", DefaultModel: "claude-haiku-5-5", APIKeyPlaceholder: "sk-ant-…",
		SupportsReasoning: true, ReasoningEfforts: []string{"none", "low", "medium", "high", "xhigh"}, DefaultReasoning: "medium"}
}

func (p claudeProvider) ListModels(ctx context.Context, key string) ([]Model, error) {
	if key == "" {
		return nil, errors.New("missing Claude API key")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.anthropic.com/v1/models?limit=1000", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-api-key", key)
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("Claude model discovery failed")
	}
	var payload struct {
		Data []Model `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil, errors.New("invalid Claude model response")
	}
	models := make([]Model, 0, len(payload.Data))
	for _, m := range payload.Data {
		if ValidClaudeModel(m.ID) {
			models = append(models, m)
		}
	}
	return models, nil
}

func (p claudeProvider) Generate(ctx context.Context, c ProviderConfig, q GenerationRequest) (GenerationResult, error) {
	return generateShared(ctx, ProviderAnthropic, p.client, "", c, q)
}
