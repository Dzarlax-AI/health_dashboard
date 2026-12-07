package health

import "testing"

func partialNightFixture(capture, assessment, finalization, stageStatus string, stages bool) MorningReportSleep {
	hours, deep, core := 5.61, 50, 200
	sleep := MorningReportSleep{ReportDate: "2026-12-07", Date: "2026-12-07", Hours: &hours, Capture: capture, Assessment: assessment, Finalization: finalization}
	sleep.Episode = &MorningSleepEpisode{StageStatus: stageStatus, AsleepMinutes: 337}
	if stages {
		sleep.Episode.DeepMinutes, sleep.Episode.CoreMinutes = &deep, &core
	}
	return sleep
}

func TestPartialNightProseEligibility(t *testing.T) {
	date := "2026-12-07"
	partial := partialNightFixture(NightCapturePartial, NightDurationPlausible, NightFinalProvisional, "recorded", true)
	if !PartialNightProseEligible(&partial, date) || !MorningSleepProseEligible(&partial, date) {
		t.Fatal("plausible partial night with stages must be prose eligible")
	}
	if MorningSleepAnalysisEligible(&partial, date) {
		t.Fatal("partial night must stay out of the complete-night analysis gate")
	}
	noStages := partialNightFixture(NightCapturePartial, NightDurationPlausible, NightFinalProvisional, "recorded", false)
	outlier := partialNightFixture(NightCapturePartial, NightDurationOutlier, NightFinalProvisional, "recorded", true)
	unknown := partialNightFixture(NightCapturePartial, NightDurationUnknown, NightFinalProvisional, "recorded", true)
	overlap := partialNightFixture(NightCapturePartial, NightDurationPlausible, NightFinalProvisional, "overlapping_stage_labels", true)
	old := partialNightFixture(NightCapturePartial, NightDurationPlausible, NightFinalProvisional, "recorded", true)
	old.Date = "2026-12-06"
	noEpisode := partial
	noEpisode.Episode = nil
	for name, sleep := range map[string]MorningReportSleep{"no stages": noStages, "outlier": outlier, "unknown": unknown, "overlapping labels": overlap, "older night": old, "no episode": noEpisode} {
		sleep := sleep
		if PartialNightProseEligible(&sleep, date) || MorningSleepProseEligible(&sleep, date) {
			t.Fatalf("%s must keep the deterministic limitation path", name)
		}
	}
	complete := partialNightFixture(NightCaptureComplete, NightDurationPlausible, NightFinalProvisional, "recorded", true)
	if PartialNightProseEligible(&complete, date) || !MorningSleepProseEligible(&complete, date) {
		t.Fatal("complete night keeps its own analysis gate")
	}
}

func TestPartialNightFactsAreRecordedSoFarWithoutComparison(t *testing.T) {
	partial := partialNightFixture(NightCapturePartial, NightDurationPlausible, NightFinalProvisional, "recorded", true)
	mean, diff := 7.0, -80
	partial.RecentRecordedMeanHours, partial.RecentRecordedNights, partial.RecentRecordedDifferenceMinutes = &mean, 5, &diff
	facts := RecordedSleepNarrativeFacts(partial, "en")
	if len(facts) != 2 || facts[0].ID != "sleep_current_recorded_duration" || facts[0].Meaning != partialSleepCurrentDurationMeaning || facts[1].ID != "sleep_recorded_architecture" {
		t.Fatalf("unexpected partial facts: %#v", facts)
	}
	complete := partialNightFixture(NightCaptureComplete, NightDurationPlausible, NightFinalProvisional, "recorded", true)
	complete.RecentRecordedMeanHours, complete.RecentRecordedNights, complete.RecentRecordedDifferenceMinutes = &mean, 5, &diff
	completeFacts := RecordedSleepNarrativeFacts(complete, "en")
	if len(completeFacts) != 3 || completeFacts[0].Meaning != recordedSleepEpisodeMeaning {
		t.Fatalf("complete night facts must carry the episode fact and comparison: %#v", completeFacts)
	}
}

// The sleep update compares observations, never prose or capture state: a
// partial night and the same night completed share one identity.
func TestPartialAndCompleteNightShareAnalysisIdentity(t *testing.T) {
	partial := partialNightFixture(NightCapturePartial, NightDurationPlausible, NightFinalProvisional, "recorded", true)
	complete := partialNightFixture(NightCaptureComplete, NightDurationPlausible, NightFinalProvisional, "recorded", true)
	if PreliminarySleepAnalysisIdentity(partial) == "" || PreliminarySleepAnalysisIdentity(partial) != SleepAnalysisIdentity(complete) {
		t.Fatal("completion with unchanged facts must not look like a changed night")
	}
}

func TestTodaySleepSlotUsesPartialNightButOverallDoesNot(t *testing.T) {
	partial := partialNightFixture(NightCapturePartial, NightDurationPlausible, NightFinalProvisional, "recorded", true)
	snapshot := func(sleep MorningReportSleep) *DailyInsightSnapshot {
		return &DailyInsightSnapshot{Date: sleep.Date,
			Domains: []DailyInsightDomain{
				{Key: "sleep", DataState: "fresh", Confidence: "provisional", Insight: DailyInsight{State: "insight", GapReason: "sleep_recorded_episode"}},
				{Key: "recovery", DataState: "fresh", Confidence: "final", Insight: DailyInsight{State: "insight"}},
			},
			NarrativeFacts: append(RecordedSleepNarrativeFacts(sleep, "en"), DailyInsightNarrativeFact{ID: "readiness_current", Domain: "recovery", Fresh: true, Statement: "Readiness 70 of 100.", Authority: "server_derived"})}
	}
	partialInput, ok := BuildAIInsightInput(snapshot(partial), "en", "sleep", nil)
	if !ok || len(partialInput.Facts) != 2 {
		t.Fatalf("partial night with stages must feed the Sleep slot: %+v", partialInput)
	}
	if overall, ok := BuildAIInsightInput(snapshot(partial), "en", "overall", nil); ok {
		for _, fact := range overall.Facts {
			if fact.Domain == "sleep" {
				t.Fatalf("overall must not use the partial night: %+v", fact)
			}
		}
	}
	complete := partialNightFixture(NightCaptureComplete, NightDurationPlausible, NightFinalProvisional, "recorded", true)
	completeInput, ok := BuildAIInsightInput(snapshot(complete), "en", "sleep", nil)
	if !ok || AIInsightInputHash(completeInput) == AIInsightInputHash(partialInput) {
		t.Fatal("completing the night must change the Today slot input hash")
	}
}
