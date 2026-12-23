package ai

import "github.com/Dzarlax-AI/go-ai/models"

// ReasoningDefault leaves the reasoning field out of the request, so the model
// applies its own default.
const ReasoningDefault = "default"

// ReasoningEffortsFor returns the reasoning levels to offer for a model:
// ReasoningDefault, then the catalogued levels this provider accepts. A model
// that is not catalogued, or has no known levels, offers only the default.
func ReasoningEffortsFor(provider, model string) []string {
	out := []string{ReasoningDefault}
	for _, effort := range catalogEfforts(provider, model) {
		if ValidReasoningEffortForProviderModel(provider, model, effort) {
			out = append(out, effort)
		}
	}
	return out
}

func catalogEfforts(provider, model string) []string {
	info, ok := models.Lookup(provider, model)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(info.Efforts))
	for _, effort := range info.Efforts {
		out = append(out, string(effort))
	}
	return out
}
