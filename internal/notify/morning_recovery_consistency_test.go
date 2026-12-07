package notify

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

// The report line and the AI evidence name one Recovery value, the one the
// Today ring shows, including while the night is still missing.
func TestMorningRecoveryLineMatchesAIEvidence(t *testing.T) {
	cases := []struct {
		name        string
		serving     string
		confidence  string
		today       int
		latest      *health.DatedValue
		want        int
		preliminary bool
	}{
		{"no night yet: ring shows latest", health.ReadinessServingMissing, health.ReadinessConfidenceProvisional, 65, &health.DatedValue{Value: 100, Date: "2026-06-14"}, 100, true},
		{"capped provisional", health.ReadinessServingCapped, health.ReadinessConfidenceProvisional, 65, &health.DatedValue{Value: 65, Date: "2026-06-14"}, 65, true},
		{"older latest keeps its own day", health.ReadinessServingStale, health.ReadinessConfidenceProvisional, 65, &health.DatedValue{Value: 88, Date: "2026-06-13"}, 88, false},
		{"final", health.ReadinessServingFresh, health.ReadinessConfidenceFinal, 80, &health.DatedValue{Value: 80, Date: "2026-06-14"}, 80, false},
		{"served zero is kept, not replaced by an older score", health.ReadinessServingFresh, health.ReadinessConfidenceFinal, 0, &health.DatedValue{Value: 72, Date: "2026-06-13"}, 0, false},
	}
	scoreRE := regexp.MustCompile(`Recovery(?::| is) (\d+) of 100`)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := sampleBriefing()
			b.ReadinessToday, b.ReadinessScore = tc.today, tc.today
			b.ReadinessLatest = tc.latest
			b.ReadinessServing = &health.ReadinessServingState{Status: tc.serving, Confidence: tc.confidence}
			sleep := health.MorningReportSleep{ReportDate: b.Date, Capture: health.NightCaptureUnknown}
			out := formatMorning(b, nil, "en", time.UTC, freshness{}, false, sleep)
			m := scoreRE.FindStringSubmatch(out)
			if m == nil {
				t.Fatalf("no recovery line:\n%s", out)
			}
			evidence := health.BuildMorningInsightEvidence(b, nil)
			if m[1] != fmt.Sprint(evidence.Readiness.Score) || evidence.Readiness.Score != tc.want {
				t.Fatalf("line %s, evidence %d, want %d:\n%s", m[1], evidence.Readiness.Score, tc.want, out)
			}
			if got := strings.Contains(out, "(preliminary)"); got != tc.preliminary {
				t.Fatalf("preliminary mark = %v, want %v:\n%s", got, tc.preliminary, out)
			}
		})
	}
}
