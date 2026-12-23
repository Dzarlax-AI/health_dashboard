package ai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	sdk "github.com/Dzarlax-AI/go-ai"
	"github.com/Dzarlax-AI/go-ai/providers/deepseek"
	"github.com/Dzarlax-AI/go-ai/providers/openrouter"
	"github.com/Dzarlax-AI/go-ai/providers/xai"
)

const (
	modelListTimeout = 15 * time.Second
	maxModelPages    = 20
)

// catalogProvider is an adapter served entirely by go-ai: generation through
// generateShared, model discovery through its ModelLister. It has no default
// model, so it stays inactive until an installation names one.
type catalogProvider struct {
	id, displayName, placeholder string
	client                       *http.Client
	// baseURL is empty for the library's default endpoint.
	baseURL string
	lister  func(sdk.Config) sdk.ModelLister
}

func (p catalogProvider) Descriptor() ProviderDescriptor {
	return ProviderDescriptor{
		ID:                p.id,
		DisplayName:       p.displayName,
		SupportsReasoning: true,
		// The levels depend on the model; see ReasoningEffortsFor.
		ReasoningEfforts:  []string{ReasoningDefault},
		APIKeyPlaceholder: p.placeholder,
		DefaultReasoning:  ReasoningDefault,
	}
}

func (p catalogProvider) Generate(ctx context.Context, c ProviderConfig, q GenerationRequest) (GenerationResult, error) {
	return generateShared(ctx, p.id, p.client, p.baseURL, c, q)
}

func (p catalogProvider) ListModels(ctx context.Context, apiKey string) ([]Model, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("API key is required")
	}
	ctx, cancel := context.WithTimeout(ctx, modelListTimeout)
	defer cancel()
	lister := p.lister(sdk.Config{APIKey: apiKey, BaseURL: p.baseURL, HTTPClient: p.client})
	var out []Model
	request := sdk.ModelsRequest{}
	for page := 0; page < maxModelPages; page++ {
		response, err := lister.ListModels(ctx, request)
		if err != nil {
			// go-ai errors carry no upstream bodies or credentials.
			return nil, fmt.Errorf("%s model discovery failed: %w", p.id, err)
		}
		for _, model := range response.Models {
			if !ValidModelID(p.id, model.ID) {
				continue
			}
			name := model.Name
			if name == "" {
				name = model.ID
			}
			out = append(out, Model{ID: model.ID, DisplayName: name})
		}
		if response.NextPageToken == "" {
			break
		}
		request.PageToken = response.NextPageToken
	}
	return out, nil
}

func newCatalogProvider(id string, client *http.Client, baseURL string) catalogProvider {
	if client == nil {
		client = &http.Client{
			Timeout:       defaultOpenAITimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	p := catalogProvider{id: id, client: client, baseURL: strings.TrimRight(baseURL, "/")}
	switch id {
	case ProviderXAI:
		p.displayName, p.placeholder = "Grok", "xai-..."
		p.lister = func(c sdk.Config) sdk.ModelLister { return xai.New(c) }
	case ProviderDeepSeek:
		p.displayName, p.placeholder = "DeepSeek", "sk-..."
		p.lister = func(c sdk.Config) sdk.ModelLister { return deepseek.New(c) }
	case ProviderOpenRouter:
		p.displayName, p.placeholder = "OpenRouter", "sk-or-..."
		p.lister = func(c sdk.Config) sdk.ModelLister { return openrouter.New(c) }
	default:
		panic("ai: unknown catalog provider " + id)
	}
	return p
}

func init() {
	for _, id := range []string{ProviderXAI, ProviderDeepSeek, ProviderOpenRouter} {
		RegisterProvider(newCatalogProvider(id, nil, ""))
	}
}
