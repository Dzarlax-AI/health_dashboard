package notify

import (
	"fmt"
	"health-receiver/internal/ai"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func TestMorningEnergyFallbackHonorsFinalGuidance(t *testing.T) {
	b := &health.BriefingResponse{Date: "2026-11-09", EnergyBank: &health.EnergyBank{Current: 80, Capacity: 100, ActionVerdict: "push_hard", VerdictReason: "Green light for hard training."}, TodayGuidance: &health.DashboardTodayGuidance{Action: "moderate", Label: "Moderate", Reason: "Confirmed inputs limit intensity.", Summary: "Choose moderate activity."}}
	for _, msg := range []string{
		formatMorning(b, nil, "en", time.UTC, freshness{}, false),
		formatMorning(b, map[string]string{ai.BlockEnergy: "Green light for hard training."}, "en", time.UTC, freshness{}, false),
	} {
		if strings.Contains(msg, "Green light") || strings.Contains(msg, "hard training") {
			t.Fatalf("uncapped Energy action escaped into report: %s", msg)
		}
		if !strings.Contains(msg, "80 of 100") || !strings.Contains(msg, "Choose moderate activity") {
			t.Fatalf("report lost reserve or final action: %s", msg)
		}
	}
}

func TestMorningReportRetainsFourDomainBlocksWithoutData(t *testing.T) {
	b := &health.BriefingResponse{Date: "2026-11-09"}
	for _, msg := range []string{formatMorning(b, nil, "en", time.UTC, freshness{}, false)} {
		previous := -1
		for _, label := range []string{"Sleep", "Recovery today", "Energy as of report", "Activity yesterday"} {
			at := strings.Index(msg, label)
			if at <= previous {
				t.Fatalf("missing or unordered %q: %s", label, msg)
			}
			previous = at
		}
	}
}

func TestMorningStableEpisodeDoesNotWaitForCalendarFinalization(t *testing.T) {
	b := &health.BriefingResponse{Date: "2026-11-09"}
	hours := 6.85
	sleep := health.MorningReportSleep{ReportDate: b.Date, Date: b.Date, Hours: &hours, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional, Observed: &health.MorningSleepReadiness{State: health.MorningSleepObservedStable, Hours: hours, Wake: time.Date(2026, 11, 9, 7, 0, 0, 0, time.UTC)}}
	for _, msg := range []string{formatMorning(b, nil, "ru", time.UTC, freshness{}, false, sleep)} {
		for _, forbidden := range []string{"предварительные", "неполные", "не подтверждена", "может измениться"} {
			if strings.Contains(msg, forbidden) {
				t.Fatalf("stable episode inherited a future calendar warning: %s", msg)
			}
		}
		if !strings.Contains(msg, "07:00") || !strings.Contains(msg, "6 ч 51 мин") {
			t.Fatalf("stable episode lost its observed facts: %s", msg)
		}
	}
}

func TestMorningRecordedNightAnalysisSurvivesObservedEpisodeRendering(t *testing.T) {
	b := &health.BriefingResponse{Date: "2026-11-09"}
	hours := 6.85
	sleep := health.MorningReportSleep{ReportDate: b.Date, Date: b.Date, Hours: &hours, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional, Observed: &health.MorningSleepReadiness{State: health.MorningSleepObservedStable, Hours: hours, Wake: time.Date(2026, 11, 9, 8, 50, 0, 0, time.UTC)}}
	analysis := "Записанные интервалы бодрствования заняли 15 минут; основная часть окна пришлась на сон."
	for _, msg := range []string{formatMorning(b, map[string]string{"SLEEP": analysis}, "ru", time.UTC, freshness{}, false, sleep)} {
		if !strings.Contains(msg, analysis) || strings.Contains(msg, "по ней одной нельзя") || strings.Contains(msg, "предварительные") {
			t.Fatalf("recorded-night analysis replaced by a caveat: %s", msg)
		}
	}
}

func TestMorningObservedEpisodeDoesNotEraseCaptureLimitations(t *testing.T) {
	b := &health.BriefingResponse{Date: "2026-11-09"}
	hours := 6.85
	for _, capture := range []string{health.NightCapturePartial, health.NightCaptureUnknown} {
		sleep := health.MorningReportSleep{ReportDate: b.Date, Date: b.Date, Hours: &hours, Capture: capture, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional, Observed: &health.MorningSleepReadiness{State: health.MorningSleepObservedStable, Hours: hours, Wake: time.Date(2026, 11, 9, 8, 50, 0, 0, time.UTC)}}
		for _, message := range []string{formatMorning(b, nil, "en", time.UTC, freshness{}, false, sleep)} {
			limitation := morningSleepCopy("en", "partial")
			if capture == health.NightCaptureUnknown {
				limitation = morningSleepCopy("en", "unknown")
			}
			if !strings.Contains(message, "08:50") || strings.Count(message, limitation) != 1 || strings.Contains(message, morningSleepCopy("en", "provisional")) {
				t.Fatalf("observed timing erased actual capture limits: %s", message)
			}
		}
		sleep.Date = "2026-11-08"
		message := formatMorning(b, nil, "en", time.UTC, freshness{}, false, sleep)
		if strings.Contains(message, morningSleepCopy("en", "no_current")) || strings.Count(message, morningSleepCopy("en", "unknown")) != 1 {
			t.Fatalf("current observed episode contradicted by older canonical coverage: %s", message)
		}
	}
}

func TestMorningRecoveryDoesNotPresentWeeklySummaryAsToday(t *testing.T) {
	b := &health.BriefingResponse{Date: "2026-11-09", ReadinessToday: 84, ReadinessTodayBand: "optimal", ReadinessTodayLabel: "Optimal", ReadinessConfidence: health.ReadinessConfidenceFinal, ReadinessServing: &health.ReadinessServingState{Status: health.ReadinessServingFresh, Confidence: health.ReadinessConfidenceFinal}, Sections: []health.BriefingSection{{Key: "recovery", Summary: "Moderate weekly recovery.", Details: []health.BriefingDetail{{Label: "HRV", Value: "38 ms"}}}}}
	for _, msg := range []string{formatMorning(b, nil, "en", time.UTC, freshness{}, false)} {
		if strings.Contains(msg, "Moderate weekly recovery") || strings.Contains(msg, "38 ms") || !strings.Contains(msg, "84") {
			t.Fatalf("today report inherited weekly assessment: %s", msg)
		}
	}
}

func TestMorningExpiredEnergyShowsDatedValueWithoutAction(t *testing.T) {
	for _, lang := range []string{"ru", "sr", "en"} {
		ls := health.GetStrings(lang)
		bank := &health.EnergyBank{Current: 64, Capacity: 95, ValueDate: "2026-12-05", Flags: []string{"missing_sleep_input"}, ActionVerdict: "push_hard", VerdictReason: "old advice"}
		bank.ExpireHeldVerdict("2026-12-08", ls)
		b := &health.BriefingResponse{Date: "2026-12-08", EnergyBank: bank, ReadinessTip: "old tip", TodayGuidance: health.PresentDashboardTodayGuidance(bank.ActionVerdict, "low", health.GuidanceReasonEnergy, "", bank.VerdictReason, ls)}
		var evening strings.Builder
		renderEnergyBank(&evening, b, lang, b.Date)
		if !strings.Contains(evening.String(), datedSuffix(lang, bank.ValueDate, b.Date)) || strings.Contains(evening.String(), "old advice") {
			t.Fatal(evening.String())
		}
		v := buildMorningReportView(b, map[string]string{ai.BlockEnergy: "old AI advice"}, lang, freshness{}, nil)
		msg := formatMorning(b, nil, lang, time.UTC, freshness{}, false)
		if v.action != "" || v.label == "" || v.domains[1].explanationAI || strings.Contains(msg, "old ") || !strings.Contains(msg, fmt.Sprintf(tr(lang, "score_of_100"), 64)+datedSuffix(lang, bank.ValueDate, b.Date)) {
			t.Fatalf("%s: %+v %s", lang, v, msg)
		}
	}
}
