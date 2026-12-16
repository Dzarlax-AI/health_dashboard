package ai

import (
	"context"
	"errors"
	"net/http"
)

// Lab routes use their own credentials and a separate Gemini adapter.
func LabProvider(id string) (Provider, error) {
	switch id {
	case ProviderGemini:
		return labGemini{}, nil
	case ProviderOpenAI, ProviderAnthropic:
		return GetProvider(id)
	}
	return nil, errors.New("unsupported insight provider")
}

type labGemini struct{ GeminiProvider }

func (labGemini) Generate(ctx context.Context, c ProviderConfig, q GenerationRequest) (GenerationResult, error) {
	return generateShared(ctx, ProviderGemini, &http.Client{Timeout: defaultOpenAITimeout}, "", c, q)
}
