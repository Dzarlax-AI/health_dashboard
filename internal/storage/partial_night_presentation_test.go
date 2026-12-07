package storage

import (
	"testing"

	"health-receiver/internal/health"
)

func TestApplyRecordedSleepPresentationPartialNightWithStages(t *testing.T) {
	hours, deep := 5.61, 50
	sleep := health.MorningReportSleep{ReportDate: "2026-12-07", Date: "2026-12-07", Hours: &hours, Capture: health.NightCapturePartial, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional,
		Episode: &health.MorningSleepEpisode{StageStatus: "recorded", AsleepMinutes: 337, DeepMinutes: &deep}}
	newSnapshot := func() *health.DailyInsightSnapshot {
		return &health.DailyInsightSnapshot{Date: "2026-12-07", Domains: []health.DailyInsightDomain{{Key: "sleep", DataState: "partial", Confidence: "partial", Insight: health.DailyInsight{State: "insufficient_data", GapReason: "sleep_partial"}}}}
	}
	snapshot := newSnapshot()
	applyRecordedSleepPresentation(snapshot, sleep, "en")
	domain := snapshot.Domains[0]
	if domain.DataState != "fresh" || domain.Confidence != "provisional" || domain.Insight.GapReason != "sleep_recorded_episode" || domain.Insight.Observation == "" {
		t.Fatalf("partial night with stages must use the recorded-episode presentation: %+v", domain)
	}
	if len(snapshot.NarrativeFacts) != 2 || snapshot.NarrativeFacts[0].ID != "sleep_current_recorded_duration" {
		t.Fatalf("unexpected facts: %+v", snapshot.NarrativeFacts)
	}
	if input, ok := health.BuildAIInsightInput(snapshot, "en", "sleep", nil); !ok || len(input.Facts) != 2 {
		t.Fatalf("Sleep slot has no input for the partial night: %+v", input)
	}

	// Without stages, outlier or older night: the partial limitation path stays.
	for name, mutate := range map[string]func(*health.MorningReportSleep){
		"no stages": func(s *health.MorningReportSleep) { s.Episode = nil },
		"outlier":   func(s *health.MorningReportSleep) { s.Assessment = health.NightDurationOutlier },
		"older":     func(s *health.MorningReportSleep) { s.Date = "2026-12-06" },
	} {
		variant := sleep
		mutate(&variant)
		untouched := newSnapshot()
		applyRecordedSleepPresentation(untouched, variant, "en")
		if untouched.Domains[0].DataState != "partial" || len(untouched.NarrativeFacts) != 0 {
			t.Fatalf("%s must keep the deterministic limitation path: %+v", name, untouched)
		}
	}
}
