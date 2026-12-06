package health

import (
	"strings"
	"testing"
)

// Partial sleep has no confirmed pending-upload signal, so the copy must
// neither claim the watch is still sending nor promise a later improvement.
func TestPartialSleepCopyMakesNoUploadOrImprovementClaim(t *testing.T) {
	banned := []string{
		"still", "sending", "later", "clearer",
		"ещё", "досыла", "позже", "точнее",
		"još", "šalje", "kasnije", "tačnij",
	}
	for _, locale := range []string{"en", "ru", "sr"} {
		observation, meaning, _ := localizedInsightDataGuidance(locale, "sleep", "partial")
		reason := GetStrings(locale)["dashboard_guidance_reason_sleep_partial"]
		text := strings.ToLower(observation + " " + meaning + " " + reason)
		for _, word := range banned {
			if strings.Contains(text, word) {
				t.Errorf("%s partial sleep copy contains %q: %q", locale, word, text)
			}
		}
	}
}
