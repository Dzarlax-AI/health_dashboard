package notify

import (
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

var contextCategoryCodes = map[string]string{
	storage.ContextPromptCategoryPoorSleep: "poor",
	storage.ContextPromptCategoryStress:    "stress",
	storage.ContextPromptCategoryTravel:    "travel",
	storage.ContextPromptCategoryUnknown:   "unknown",
	storage.ContextPromptCategorySkip:      "skip",
}

// ContextPromptOptions returns the localized title and ordered answer options
// for a context prompt, shared across iOS and Web.
func ContextPromptOptions(lang string, allowedCategories []string) (string, []CheckinOption) {
	t := health.GetStrings(lang)
	if len(allowedCategories) == 0 {
		allowedCategories = storage.DefaultContextPromptCategories
	}
	opts := make([]CheckinOption, 0, len(allowedCategories))
	for _, category := range allowedCategories {
		if _, ok := contextCategoryCodes[category]; !ok {
			continue
		}
		opts = append(opts, CheckinOption{
			ID:    category,
			Label: t["context_prompt_btn_"+category],
		})
	}
	return t["context_prompt_low_sleep_text"], opts
}
