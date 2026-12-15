package storage

import (
	"context"
	"math"

	"health-receiver/internal/health"
)

// Canonical finality bounds narrative claims, independently of the legacy
// physiology score's confidence. This does not recompute scores or actions.
func briefingForInsightSleep(b *health.BriefingResponse, sleep health.MorningReportSleep) *health.BriefingResponse {
	if b == nil || b.Sleep == nil {
		return b
	}
	// Legacy and canonical totals can differ by subsecond rounding.
	const halfSecondHours = 0.5 / 3600
	if sleep.HasUsableFinalNight(b.Date) && b.Sleep.LatestDate == b.Date && b.Sleep.LatestTotal != nil && math.Abs(*b.Sleep.LatestTotal-*sleep.Hours) < halfSecondHours {
		return b
	}
	copy := *b
	quality := health.SleepQualityBreakdown{Confidence: health.SleepQualityConfidencePartial}
	copy.SleepQuality = &quality
	return &copy
}

func (s *DB) insightSleepBriefing(ctx context.Context, b *health.BriefingResponse) (*health.BriefingResponse, health.MorningReportSleep, error) {
	if b == nil {
		return nil, health.MorningReportSleep{}, nil
	}
	sleep, night, err := s.morningReportNight(ctx, b.Date, b.Date)
	if err != nil {
		// Archived profiles can predate the optional canonical night tables.
		// Other insight domains still have their own dated evidence.
		empty := health.MorningReportSleep{}
		return briefingForInsightSleep(b, empty), empty, nil
	}
	if night != nil && (health.MorningSleepAnalysisEligible(&sleep, b.Date) || health.PreliminaryMorningSleepExplanationEligible(&sleep, b.Date)) {
		sleep.Episode, sleep.AnalysisStatus, err = s.recordedMorningSleepEpisode(ctx, *night)
		if err != nil {
			return nil, health.MorningReportSleep{}, err
		}
		if sleep.Episode == nil {
			sleep.Episode = health.RecordedSleepAggregate(b, b.Date, night.Source, night.DurationHours)
		}
	}
	if err := s.attachRecentSleepComparison(ctx, &sleep, b); err != nil {
		return nil, health.MorningReportSleep{}, err
	}
	return briefingForInsightSleep(b, sleep), sleep, nil
}

// A complete recorded episode is fresh factual data even while the future
// calendar window remains open. Keep its confidence provisional for claims.
func applyRecordedSleepPresentation(snapshot *health.DailyInsightSnapshot, sleep health.MorningReportSleep, lang string) {
	if snapshot == nil || sleep.Date != snapshot.Date || sleep.Assessment != health.NightDurationPlausible || sleep.Hours == nil {
		return
	}
	// A partial night with recorded stages keeps its public, factual Sleep
	// domain (partial, with its gap reason and remediation). Only the Sleep AI
	// slot input receives the recorded stage fact, through an explicit path in
	// health.aiInsightPartialSleepSafeFacts; Overall never sees it.
	// Duration and stages come together from the same canonical night, so the
	// slot never pairs a briefing total from one source with another
	// source's stages.
	if health.PartialNightProseEligible(&sleep, snapshot.Date) {
		sleep.ReportDate = snapshot.Date
		current := health.RecordedSleepNarrativeFacts(sleep, lang)
		replaced := make(map[string]bool, len(current))
		for _, fact := range current {
			replaced[fact.ID] = true
		}
		facts := make([]health.DailyInsightNarrativeFact, 0, len(snapshot.NarrativeFacts)+len(current))
		for _, fact := range snapshot.NarrativeFacts {
			if !(fact.Domain == "sleep" && replaced[fact.ID]) {
				facts = append(facts, fact)
			}
		}
		snapshot.NarrativeFacts = append(facts, current...)
		return
	}
	if sleep.Capture != health.NightCaptureComplete {
		return
	}
	if sleep.Finalization == health.NightFinalFinal {
		sleep.ReportDate = snapshot.Date
		for _, fact := range health.RecordedSleepNarrativeFacts(sleep, lang) {
			if fact.ID == "sleep_recorded_architecture" {
				snapshot.NarrativeFacts = append(snapshot.NarrativeFacts, fact)
			}
		}
		return
	}
	if sleep.Finalization != health.NightFinalProvisional {
		return
	}
	facts := make([]health.DailyInsightNarrativeFact, 0, len(snapshot.NarrativeFacts)+1)
	sleep.ReportDate = snapshot.Date
	for _, fact := range snapshot.NarrativeFacts {
		if fact.Domain != "sleep" {
			facts = append(facts, fact)
		}
	}
	currentFacts := health.RecordedSleepNarrativeFacts(sleep, lang)
	snapshot.NarrativeFacts = append(facts, currentFacts...)
	for i := range snapshot.Domains {
		d := &snapshot.Domains[i]
		if d.Key != "sleep" {
			continue
		}
		d.DataState, d.Confidence = "fresh", "provisional"
		d.Insight.State, d.Insight.AnswerKind = "insight", health.DailyInsightAnswerFactual
		d.Insight.GapReason, d.Insight.Remediation = "sleep_recorded_episode", ""
		d.Insight.Meaning = ""
		d.Insight.Observation = health.RecordedSleepAnalysisText(sleep, lang)
		if d.Insight.Observation == "" {
			d.Insight.Observation = health.RecordedSleepEpisodeFact(lang, *sleep.Hours).Statement
		}
		d.Insight.ClaimID = ""
		d.Insight.NextStep = nil
	}
}
