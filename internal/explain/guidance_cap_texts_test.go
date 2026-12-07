package explain

import (
	"testing"

	"health-receiver/internal/health"
)

// The dashboard guidance names a readiness cap with the same words the readiness
// explanation uses; internal/health cannot import this package, so the labels are
// duplicated in its i18n tables and pinned here.
func TestDashboardGuidanceCapLabelsMatchReadinessCapTexts(t *testing.T) {
	for _, lang := range []string{"en", "ru", "sr"} {
		texts := NewTexts(nil, lang)
		ls := health.GetStrings(lang)
		for _, key := range []string{"stress_headline", "sleep_debt_headline", "illness_suspicion_high", "illness_suspicion_moderate"} {
			if got, want := ls["dashboard_guidance_cap_"+key], texts.Get("readiness.cap_"+key); got == "" || got != want {
				t.Errorf("%s %s: guidance label %q, readiness text %q", lang, key, got, want)
			}
		}
		if ls["dashboard_guidance_cap_generic"] == "" {
			t.Errorf("%s: missing generic cap label", lang)
		}
	}
}
