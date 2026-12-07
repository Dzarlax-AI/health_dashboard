package health

import (
	"strings"
	"testing"
)

func TestIllnessSafetyCapLocalizesReason(t *testing.T) {
	for _, lang := range []string{"en", "ru", "sr"} {
		resp := &BriefingResponse{IllnessSuspicion: &IllnessSuspicion{Confidence: IllnessConfidenceModerate, Pattern: IllnessPatternAutonomicProdrome, Reason: illnessReason(IllnessConfidenceModerate, IllnessPatternAutonomicProdrome)}}
		ApplyIllnessSafetyCap(resp, GetStrings(lang))
		reason := resp.IllnessSuspicion.Reason
		if reason == "" || strings.Contains(reason, "autonomic") {
			t.Fatalf("%s: reason not localized: %q", lang, reason)
		}
		if lang == "ru" && !strings.Contains(reason, "Это не диагноз") {
			t.Fatalf("ru reason: %q", reason)
		}
	}
	for _, c := range []string{IllnessConfidenceHigh, IllnessConfidenceModerate, IllnessConfidenceLow, IllnessConfidenceNone} {
		for _, p := range []string{IllnessPatternRespiratory, IllnessPatternAutonomicProdrome} {
			if got := localizedIllnessReason(GetStrings("ru"), c, p); got == illnessReason(c, p) {
				t.Fatalf("ru %s/%s fell back to English: %q", c, p, got)
			}
		}
	}
}
