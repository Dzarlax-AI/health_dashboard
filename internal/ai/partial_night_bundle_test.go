package ai

import (
	"strings"
	"testing"

	"health-receiver/internal/health"
)

func partialNightEvidence(capture string) health.MorningInsightEvidence {
	hours, deep, core := 5.61, 50, 200
	return health.MorningInsightEvidence{Date: "2026-12-07", VerdictReason: "Steady.", Action: "Easy.", NightSleep: &health.MorningReportSleep{
		ReportDate: "2026-12-07", Date: "2026-12-07", Hours: &hours, Capture: capture, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional,
		Episode: &health.MorningSleepEpisode{StageStatus: "recorded", AsleepMinutes: 337, DeepMinutes: &deep, CoreMinutes: &core},
	}}
}

func TestPartialNightPayloadIsMarkedRecordedSoFar(t *testing.T) {
	evidence := partialNightEvidence(health.NightCapturePartial)
	health.NormalizeMorningInsightEvidence(&evidence, "en")
	payload, err := MorningProviderPayload(evidence)
	if err != nil {
		t.Fatal(err)
	}
	text := string(payload)
	for _, want := range []string{`"recorded_so_far":true`, `"deep_minutes":50`, `"recorded_sleep_minutes":337`} {
		if !strings.Contains(text, want) {
			t.Fatalf("payload lacks %s: %s", want, text)
		}
	}
	for _, banned := range []string{"capture", "finalization", "provisional", "partial", "comparison", "prior_comparable"} {
		if strings.Contains(text, banned) {
			t.Fatalf("payload exposes %q: %s", banned, text)
		}
	}
	if !strings.Contains(comparisonPrompt(evidence), "recorded so far") {
		t.Fatal("partial night needs the recorded-so-far instruction")
	}
	if schema := insightBundleSchema(true, &evidence); schema.Schema["properties"].(map[string]any)["sleep"].(map[string]any)["enum"] != nil {
		t.Fatal("partial night with stages writes free text, not an enum choice")
	}
}

func TestPartialToCompleteChangesBundleHash(t *testing.T) {
	partial, complete := partialNightEvidence(health.NightCapturePartial), partialNightEvidence(health.NightCaptureComplete)
	health.NormalizeMorningInsightEvidence(&partial, "en")
	health.NormalizeMorningInsightEvidence(&complete, "en")
	if HashInsightBundle(partial) == "" || HashInsightBundle(partial) == HashInsightBundle(complete) {
		t.Fatal("completing the night must change the evidence hash so the bundle regenerates")
	}
}

func TestPartialNightWithoutStagesKeepsEnumPath(t *testing.T) {
	evidence := partialNightEvidence(health.NightCapturePartial)
	evidence.NightSleep.Episode = nil
	health.NormalizeMorningInsightEvidence(&evidence, "en")
	if schema := insightBundleSchema(true, &evidence); schema.Schema["properties"].(map[string]any)["sleep"].(map[string]any)["enum"] == nil {
		t.Fatal("a night without stages keeps the deterministic limitation choice")
	}
	payload, _ := MorningProviderPayload(evidence)
	if strings.Contains(string(payload), "recorded_so_far") {
		t.Fatalf("no stages, no prose marker: %s", payload)
	}
}
