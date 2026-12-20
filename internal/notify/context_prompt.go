package notify

import (
	"strings"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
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

func PersonFactPromptOptions(lang, reason string, allowed []string) (string, []CheckinOption) {
	title := dbtmetrics.Localized{EN: "What should I keep in mind when giving you advice?", RU: "Что мне учесть в советах для тебя?", SR: "Šta da uzmem u obzir u savetima za tebe?"}
	labels := map[string]dbtmetrics.Localized{
		"nothing": {EN: "Nothing", RU: "Ничего", SR: "Ništa"},
		"yes":     {EN: "Yes", RU: "Да", SR: "Da"},
		"no":      {EN: "No", RU: "Нет", SR: "Ne"},
	}
	if code, ok := strings.CutPrefix(reason, storage.PersonFactRenew); ok {
		title = map[string]dbtmetrics.Localized{
			"leg":  {EN: "Should I still suggest going easy on your leg?", RU: "Всё ещё нужно беречь ногу?", SR: "Da li i dalje treba da čuvaš nogu?"},
			"back": {EN: "Should I still suggest going easy on your back?", RU: "Всё ещё нужно беречь спину?", SR: "Da li i dalje treba da čuvaš leđa?"},
			"arm":  {EN: "Should I still suggest going easy on your arm?", RU: "Всё ещё нужно беречь руку?", SR: "Da li i dalje treba da čuvaš ruku?"},
			"cold": {EN: "Do you still have a cold?", RU: "У тебя всё ещё простуда?", SR: "Da li još imaš prehladu?"},
		}[code]
	}
	var opts []CheckinOption
	for _, code := range allowed {
		label := labels[code].For(lang)
		if label == "" {
			label = dbtmetrics.Presentation().Conclusions.FactLabels[code].For(lang)
		}
		opts = append(opts, CheckinOption{ID: code, Label: label})
	}
	return title.For(lang), opts
}
