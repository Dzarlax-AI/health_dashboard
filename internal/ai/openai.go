package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

const defaultOpenAIModel = "gpt-5.6-luna"
const defaultOpenAITimeout = 120 * time.Second

type OpenAIProvider struct {
	client  *http.Client
	baseURL string
}

func NewOpenAIProvider(client *http.Client, baseURL string) *OpenAIProvider {
	if client == nil {
		client = &http.Client{Timeout: defaultOpenAITimeout}
	}
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	return &OpenAIProvider{
		client:  client,
		baseURL: strings.TrimRight(baseURL, "/"),
	}
}

func (p *OpenAIProvider) Descriptor() ProviderDescriptor {
	return ProviderDescriptor{
		ID:                ProviderOpenAI,
		DisplayName:       "OpenAI",
		DefaultModel:      defaultOpenAIModel,
		SupportsReasoning: true,
		ReasoningEfforts:  []string{"none", "low", "medium", "high", "xhigh", "max"},
		APIKeyPlaceholder: "sk-...",
		DefaultReasoning:  "none",
	}
}

func (p *OpenAIProvider) ListModels(ctx context.Context, apiKey string) ([]Model, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("API key is required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+"/models", nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("openai API error (status %d)", resp.StatusCode)
	}
	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("unmarshal response: %w", err)
	}
	out := make([]Model, 0, len(result.Data))
	for _, model := range result.Data {
		// /models does not expose a reliable text-output capability map. Return
		// the complete server result as editable suggestions rather than hiding
		// future models behind a name heuristic.
		out = append(out, Model{ID: model.ID, DisplayName: model.ID})
	}
	sort.Slice(out, func(i, j int) bool {
		iText := openAITextModelRank(out[i].ID)
		jText := openAITextModelRank(out[j].ID)
		if iText != jText {
			return iText < jText
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (p *OpenAIProvider) Generate(ctx context.Context, cfg ProviderConfig, generation GenerationRequest) (GenerationResult, error) {
	if err := RejectSensitiveMetrics(generation.UserPayload); err != nil {
		return GenerationResult{}, err
	}
	if cfg.APIKey == "" {
		return GenerationResult{}, fmt.Errorf("openai API key is not configured")
	}
	cfg = effectiveOpenAIConfig(cfg)
	if isOpenAIReasoningModel(cfg.Model) {
		if cfg.ReasoningEffort != ReasoningDefault && !ValidReasoningEffort(cfg.ReasoningEffort) {
			return GenerationResult{}, fmt.Errorf("invalid OpenAI reasoning effort %q", cfg.ReasoningEffort)
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.Model)), "gpt-6-astra") && cfg.ReasoningEffort == "none" {
			return GenerationResult{}, fmt.Errorf("OpenAI model %q does not support reasoning effort none", cfg.Model)
		}
	}
	return generateShared(ctx, ProviderOpenAI, p.client, p.baseURL, cfg, generation)
}

func effectiveOpenAIConfig(cfg ProviderConfig) ProviderConfig {
	if cfg.Model == "" {
		cfg.Model = defaultOpenAIModel
	}
	if cfg.MaxOutputTokens <= 0 {
		cfg.MaxOutputTokens = DefaultMaxOutputTokens
	}
	if !isOpenAIReasoningModel(cfg.Model) {
		cfg.ReasoningEffort = ""
	} else if cfg.ReasoningEffort == "" {
		cfg.ReasoningEffort = "none"
		if isGPT6Model(cfg.Model) {
			cfg.ReasoningEffort = "medium"
		}
	}
	return cfg
}

func ValidReasoningEffort(value string) bool {
	switch value {
	case "none", "low", "medium", "high", "xhigh", "max":
		return true
	default:
		return false
	}
}

func isOpenAIReasoningModel(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	if strings.HasPrefix(model, "gpt-5") || isGPT6Model(model) {
		return true
	}
	return len(model) > 1 && model[0] == 'o' && model[1] >= '0' && model[1] <= '9'
}

func isGPT6Model(model string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "gpt-6")
}

func supportsOpenAIVerbosity(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(model, "gpt-5")
}

func openAITextModelRank(model string) int {
	model = strings.ToLower(strings.TrimSpace(model))
	if strings.HasPrefix(model, "gpt-") || isOpenAIReasoningModel(model) {
		return 0
	}
	return 1
}

func init() {
	RegisterProvider(NewOpenAIProvider(nil, ""))
}
