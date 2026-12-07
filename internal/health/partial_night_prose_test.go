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
		facts := []DailyInsightNarrativeFact{RecordedSleepDurationFact("en", *sleep.Hours)}
		for _, fact := range RecordedSleepNarrativeFacts(sleep, "en") {
			if fact.ID == "sleep_recorded_architecture" {
				facts = append(facts, fact)
			}
		}
		facts = append(facts, DailyInsightNarrativeFact{ID: "readiness_current", Domain: "recovery", Fresh: true, Statement: "Readiness 70 of 100.", Authority: "server_derived", EvidenceIDs: []string{"readiness_current"}})
		return &DailyInsightSnapshot{Date: sleep.Date,
			Primary: DailyInsight{State: "insight", AnswerKind: DailyInsightAnswerFactual},
			Domains: []DailyInsightDomain{
				{Key: "sleep", DataState: "partial", Confidence: "partial", Insight: DailyInsight{State: "insufficient_data", GapReason: "sleep_partial"}},
				{Key: "recovery", DataState: "fresh", Confidence: "final", Insight: DailyInsight{State: "insight"}},
			},
			NarrativeFacts: facts}
	}
	partialInput, ok := BuildAIInsightInput(snapshot(partial), "en", "sleep", nil)
	if !ok || len(partialInput.Facts) != 2 || partialInput.Facts[1].ID != "sleep_recorded_architecture" {
		t.Fatalf("partial night with stages must feed the Sleep slot: %+v", partialInput)
	}
	overall, ok := BuildAIInsightInput(snapshot(partial), "en", "overall", nil)
	if !ok {
		t.Fatal("overall input must exist for the isolation check")
	}
	recovery := false
	for _, fact := range overall.Facts {
		if fact.Domain == "sleep" {
			t.Fatalf("overall must not use the partial night: %+v", fact)
		}
		recovery = recovery || fact.ID == "readiness_current"
	}
	if !recovery {
		t.Fatalf("overall lost its recovery fact: %+v", overall.Facts)
	}
	// Without the stage fact the slot keeps only the duration.
	bare := snapshot(partial)
	bare.NarrativeFacts = append(bare.NarrativeFacts[:1], bare.NarrativeFacts[2:]...)
	if input, ok := BuildAIInsightInput(bare, "en", "sleep", nil); !ok || len(input.Facts) != 1 {
		t.Fatalf("duration only expected: %+v", input)
	}
}

func TestUnspecifiedOnlyEpisodeIsNotStaged(t *testing.T) {
	unspecified := 337
	if (&MorningSleepEpisode{StageStatus: "recorded", UnspecifiedMinutes: &unspecified}).HasRecordedStages() {
		t.Fatal("unspecified-only intervals are not stages")
	}
	// The aggregate fallback with only unspecified minutes yields the same.
	b := &BriefingResponse{Date: "2026-12-07", Sleep: &SleepAnalysis{LatestDate: "2026-12-07", LatestTotal: floatPtr(5.61), Sources: []SleepSourceSummary{{Source: "watch", Total: 5.61, Unspecified: 5.61}}}}
	if e := RecordedSleepAggregate(b, "2026-12-07", "watch", 5.61); e == nil || e.HasRecordedStages() {
		t.Fatalf("aggregate unspecified-only must not count as staged: %+v", e)
	}
	core := 100
	if !(&MorningSleepEpisode{StageStatus: "recorded", CoreMinutes: &core}).HasRecordedStages() {
		t.Fatal("core minutes are a stage")
	}
}
