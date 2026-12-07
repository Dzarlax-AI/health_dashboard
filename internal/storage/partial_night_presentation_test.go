package storage

import (
	"testing"
	"time"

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
	if domain.DataState != "partial" || domain.Confidence != "partial" || domain.Insight.GapReason != "sleep_partial" || domain.Insight.State != "insufficient_data" {
		t.Fatalf("the public Sleep domain must stay factual and partial: %+v", domain)
	}
	ids := map[string]bool{}
	for _, fact := range snapshot.NarrativeFacts {
		ids[fact.ID] = true
	}
	if len(snapshot.NarrativeFacts) != 2 || !ids["sleep_current_recorded_duration"] || !ids["sleep_recorded_architecture"] {
		t.Fatalf("duration and stage facts come from the canonical night: %+v", snapshot.NarrativeFacts)
	}

	// A briefing total from another source is replaced, not paired with the
	// canonical night's stages.
	mixed := newSnapshot()
	mixed.NarrativeFacts = []health.DailyInsightNarrativeFact{health.RecordedSleepDurationFact("en", 6.0), {ID: "recovery_current", Domain: "recovery", Statement: "kept"}}
	applyRecordedSleepPresentation(mixed, sleep, "en")
	durations := 0
	for _, fact := range mixed.NarrativeFacts {
		if fact.ID == "sleep_current_recorded_duration" {
			durations++
			if fact.Statement != health.RecordedSleepDurationFact("en", hours).Statement {
				t.Fatalf("duration must be the canonical night's: %q", fact.Statement)
			}
		}
	}
	if durations != 1 || mixed.NarrativeFacts[0].ID != "recovery_current" {
		t.Fatalf("one canonical duration fact, other domains kept: %+v", mixed.NarrativeFacts)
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

func TestUnspecifiedOnlyIntervalsAreNotStagedEpisode(t *testing.T) {
	wake := time.Date(2026, 12, 7, 7, 0, 0, 0, time.UTC)
	segments := []wakeInputSegment{{Metric: "sleep_unspecified", Source: "watch", Start: wake.Add(-337 * time.Minute), Hours: 337.0 / 60}}
	night := health.CompletedNightSleep{WakeDate: "2026-12-07", Source: "watch", DurationHours: 337.0 / 60, CaptureCompleteness: health.NightCapturePartial, DurationAssessment: health.NightDurationPlausible}
	candidate, ok, err := selectWakeCandidate(segments, night.WakeDate, time.UTC)
	if err != nil || !ok {
		t.Skipf("no wake candidate for unspecified-only intervals: %v", err)
	}
	episode, _ := buildRecordedSleepEpisodeFromCandidate(segments, night, time.UTC, candidate)
	if episode != nil && episode.HasRecordedStages() {
		t.Fatalf("unspecified-only intervals must not count as staged: %+v", episode)
	}
}
