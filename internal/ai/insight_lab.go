package ai

import (
	"context"
	"errors"
	"net/http"
)

// LabProvider deliberately keeps experimental adapters out of installation-wide settings.
func LabProvider(id string) (Provider, error) {
	switch id {
	case "anthropic":
		return claudeProvider{}, nil
	case ProviderGemini:
		return labGemini{}, nil
	case ProviderOpenAI:
		return GetProvider(id)
	}
	return nil, errors.New("unsupported insight provider")
}

type labGemini struct{ GeminiProvider }

func (labGemini) Generate(ctx context.Context, c ProviderConfig, q GenerationRequest) (GenerationResult, error) {
	return generateShared(ctx, ProviderGemini, &http.Client{Timeout: defaultOpenAITimeout}, "", c, q)
}

type claudeProvider struct{}

func (claudeProvider) Descriptor() ProviderDescriptor {
	return ProviderDescriptor{ID: "anthropic", DisplayName: "Claude", SupportsReasoning: true, ReasoningEfforts: []string{"none", "low", "medium", "high", "xhigh"}, DefaultReasoning: "medium"}
}
func (claudeProvider) ListModels(context.Context, string) ([]Model, error) {
	return nil, errors.New("enter a Claude model ID")
}
func (claudeProvider) Generate(ctx context.Context, c ProviderConfig, q GenerationRequest) (GenerationResult, error) {
	return generateShared(ctx, "anthropic", &http.Client{Timeout: defaultOpenAITimeout}, "", c, q)
}
