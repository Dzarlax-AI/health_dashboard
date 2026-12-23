package ai

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"
)

const (
	ProviderGemini = "gemini"
	ProviderOpenAI = "openai"
	// Providers without a default model: an installation names one itself.
	ProviderXAI        = "xai"
	ProviderDeepSeek   = "deepseek"
	ProviderOpenRouter = "openrouter"

	DefaultMaxOutputTokens = 5000
	PromptRevision         = "health-briefing-v15-qualitative-note"
	SynthesisMaxTokens     = 2048 // a full Russian bundle needs ~1.4k output tokens
)

// Model describes a model exposed by an AI provider.
type Model struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

// ProviderDescriptor contains non-secret provider metadata used by the Admin
// UI. Installation-specific configuration never lives in the registry.
type ProviderDescriptor struct {
	ID                string   `json:"id"`
	DisplayName       string   `json:"display_name"`
	DefaultModel      string   `json:"default_model"`
	SupportsReasoning bool     `json:"supports_reasoning"`
	ReasoningEfforts  []string `json:"reasoning_efforts,omitempty"`
	APIKeyPlaceholder string   `json:"api_key_placeholder"`
	DefaultReasoning  string   `json:"default_reasoning,omitempty"`
}

// ValidReasoningEffortForProvider keeps the Admin API from accepting a value
// that a selected adapter cannot represent. Provider-specific lists are
// deliberately explicit: "high" does not mean the same thing across vendors.
func ValidReasoningEffortForProvider(descriptor ProviderDescriptor, value string) bool {
	if !descriptor.SupportsReasoning {
		return value == ""
	}
	for _, allowed := range descriptor.ReasoningEfforts {
		if value == allowed {
			return true
		}
	}
	return false
}

// ValidReasoningEffortForProviderModel applies the model-sensitive Gemini 3
// matrix at the single boundary where an editable model and reasoning value
// become a provider request. Other providers accept their descriptor list and
// the levels catalogued for the model. Every provider accepts
// ReasoningDefault, which sends no reasoning field.
func ValidReasoningEffortForProviderModel(providerID, model, value string) bool {
	provider, err := GetProvider(providerID)
	if err != nil {
		return false
	}
	if value == ReasoningDefault {
		return true
	}
	if providerID == ProviderGemini && isGemini3Model(model) {
		return ValidGeminiThinkingLevel(model, value)
	}
	if ValidReasoningEffortForProvider(provider.Descriptor(), value) {
		return true
	}
	// Gemini's native path cannot send more than its descriptor list.
	return providerID != ProviderGemini && slices.Contains(catalogEfforts(providerID, model), value)
}

// ProviderConfig is the active provider's resolved configuration. Adapters
// ignore fields they do not support.
type ProviderConfig struct {
	APIKey          string
	Model           string
	MaxOutputTokens int
	ReasoningEffort string
}

// GenerationRequest is deliberately provider-neutral. Each adapter translates
// it to the request shape required by its upstream API.
type GenerationRequest struct {
	Prompt         string
	UserPayload    []byte
	Language       string
	ResponseSchema *ResponseSchema
}

// ResponseSchema is the small JSON Schema subset shared by all adapters.
// Providers translate it into their native structured-output request shape.
type ResponseSchema struct {
	Name   string
	Schema map[string]any
}

type GenerationResult struct {
	CachedInputTokens int64
	Text              string
	RequestPayload    []byte
	RequestID         string
	InputTokens       int64
	OutputTokens      int64
	TotalTokens       int64
	FinishReason      string
	Attempts          int
	Latency           time.Duration
}

// Provider is the only vendor-specific boundary used by the block
// orchestrator.
type Provider interface {
	Descriptor() ProviderDescriptor
	ListModels(ctx context.Context, apiKey string) ([]Model, error)
	Generate(ctx context.Context, cfg ProviderConfig, req GenerationRequest) (GenerationResult, error)
}

var providerRegistry = struct {
	sync.RWMutex
	byID map[string]Provider
}{byID: make(map[string]Provider)}

// RegisterProvider installs an adapter. Duplicate IDs panic at process start
// because silently replacing a provider would make routing ambiguous.
func RegisterProvider(provider Provider) {
	if provider == nil {
		panic("ai: register nil provider")
	}
	id := provider.Descriptor().ID
	if id == "" {
		panic("ai: register provider with empty ID")
	}
	providerRegistry.Lock()
	defer providerRegistry.Unlock()
	if _, exists := providerRegistry.byID[id]; exists {
		panic("ai: duplicate provider ID " + id)
	}
	providerRegistry.byID[id] = provider
}

func GetProvider(id string) (Provider, error) {
	providerRegistry.RLock()
	defer providerRegistry.RUnlock()
	provider, ok := providerRegistry.byID[id]
	if !ok {
		return nil, fmt.Errorf("unknown AI provider %q", id)
	}
	return provider, nil
}

func ProviderDescriptors() []ProviderDescriptor {
	providerRegistry.RLock()
	defer providerRegistry.RUnlock()
	out := make([]ProviderDescriptor, 0, len(providerRegistry.byID))
	for _, provider := range providerRegistry.byID {
		out = append(out, provider.Descriptor())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// GenerationFingerprint invalidates a cached block whenever output-affecting
// configuration changes, even if its health metrics are unchanged.
type GenerationFingerprint struct {
	Provider        string
	Model           string
	ReasoningEffort string
	MaxOutputTokens int
	PromptRevision  string
}

func HashForGeneration(inputHash string, fingerprint GenerationFingerprint) string {
	return hashInputs(struct {
		InputHash   string
		Fingerprint GenerationFingerprint
	}{inputHash, fingerprint})
}
