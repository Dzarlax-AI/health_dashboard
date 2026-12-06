package health

import (
	"strings"
	"testing"
)

// The verdict reason must not name a cause that did not fire. These checks
// cover the two paths where one reason key serves several triggers.

func assertReasonAvoids(t *testing.T, lang, reason string, causes []string) {
	t.Helper()
	if strings.TrimSpace(reason) == "" {
		t.Fatalf("%s reason is empty", lang)
	}
	lower := strings.ToLower(reason)
	for _, cause := range causes {
		if strings.Contains(lower, cause) {
			t.Errorf("%s reason names %q although it did not fire: %q", lang, cause, reason)
		}
	}
}

// active_recovery chosen by HRV alone, with a high bank and no activity:
// the reason must not blame today's activity or a low reserve.
func TestVerdictReasonV2HRVOnlyActiveRecoveryDoesNotBlameActivity(t *testing.T) {
	const bank, hrvZ = 80, -0.6
	if verdict := ChooseVerdictV2(hrvZ, bank, DefaultV2VerdictBands()); verdict != "active_recovery" {
		t.Fatalf("fixture verdict = %q, want active_recovery from HRV alone", verdict)
	}
	for _, lang := range []string{"en", "ru", "sr"} {
		reason := BuildVerdictReasonV2("active_recovery", bank, hrvZ, GetStrings(lang))
		assertReasonAvoids(t, lang, reason, []string{
			"activit", "активност", "aktivnost", "reserve", "запас", "rezerv", "energy is low",
		})
	}
}

// Legacy active_recovery with stress >= 50 can be driven by an elevated
// resting heart rate alone; the reason must not claim HRV is low.
func TestLegacyVerdictReasonStressFromRestingHRDoesNotBlameHRV(t *testing.T) {
	const strain, stress, hrvZ = 10, 60, 0.3
	for _, lang := range []string{"en", "ru", "sr"} {
		reason := buildVerdictReason("active_recovery", 70, 90, strain, stress, hrvZ, GetStrings(lang))
		assertReasonAvoids(t, lang, reason, []string{
			"hrv", "вср", "вариабельн", "varijabiln", "activit", "активност", "aktivnost",
		})
	}
}
