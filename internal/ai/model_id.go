package ai

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// go-ai rejects longer IDs for most providers.
const maxModelIDLength = 128

// ValidModelID reports whether model is shaped like an ID of this provider.
// It does not say that the model exists. OpenRouter IDs look like
// "vendor/model", "vendor/model:variant" or "~vendor/model-latest"; elsewhere
// only OpenAI fine-tuned IDs may carry a slash.
func ValidModelID(provider, model string) bool {
	if model == "" || len(model) > maxModelIDLength || !utf8.ValidString(model) {
		return false
	}
	for _, r := range model {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	if provider == ProviderOpenRouter {
		vendor, name, routed := strings.Cut(strings.TrimPrefix(model, "~"), "/")
		if !routed {
			return vendor != "" && !strings.HasPrefix(model, "~")
		}
		return vendor != "" && name != "" && !strings.Contains(name, "/")
	}
	return !strings.Contains(model, "/") || provider == ProviderOpenAI && strings.HasPrefix(model, "ft:")
}
