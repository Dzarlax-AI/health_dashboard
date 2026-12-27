package notify

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/ai"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

func TestResolveMorningWakeStatusAllowsForcedSendAfterDetectorError(t *testing.T) {
	wakeErr := errors.New("wake detector unavailable")
	status, err := resolveMorningWakeStatus(storage.MorningWakeStatus{}, wakeErr, true)
	if err != nil || status.Reason != "query_error" {
		t.Fatalf("forced status=%+v err=%v", status, err)
	}
	if _, err := resolveMorningWakeStatus(storage.MorningWakeStatus{Reason: "steps_query_error"}, wakeErr, false); !errors.Is(err, wakeErr) {
		t.Fatalf("non-forced error=%v, want detector error", err)
	}
}

// Morning report timing is independent from the check-in response window.
func TestMorningCapTimeKeepsDeadlineIndependentFromCheckin(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Belgrade")
	enter := time.Date(2026, 5, 19, 10, 0, 0, 0, loc)

	t.Run("adaptive cap already past remains unchanged", func(t *testing.T) {
		cfg := Config{
			Timezone:           "Europe/Belgrade",
			MorningWeekdayHour: 10,
			TypicalWakeHour:    7,
			TypicalWakeMinute:  47,
			TypicalWakeOK:      true,
		}
		cap := cfg.MorningCapTime(enter)
		want := time.Date(2026, 5, 19, 8, 47, 0, 0, loc)
		if !cap.Equal(want) {
			t.Fatalf("cap=%s want=%s (computed deadline)", cap.Format("15:04"), want.Format("15:04"))
		}
	})

	t.Run("adaptive cap in the future → untouched", func(t *testing.T) {
		// Late riser: wakes at 11:00, cap = 12:00. Scheduler enters at
		// 10:00 → cap is in the future and remains fixed.
		cfg := Config{
			Timezone:           "Europe/Belgrade",
			MorningWeekdayHour: 10,
			TypicalWakeHour:    11,
			TypicalWakeMinute:  0,
			TypicalWakeOK:      true,
		}
		cap := cfg.MorningCapTime(enter)
		want := time.Date(2026, 5, 19, 12, 0, 0, 0, loc)
		if !cap.Equal(want) {
			t.Fatalf("cap=%s want=%s (adaptive cap, untouched)", cap.Format("15:04"), want.Format("15:04"))
		}
	})

	t.Run("static fallback cap in the future → untouched", func(t *testing.T) {
		// No typical-wake data, no MorningCapHour override → default
		// morning_hour+4 = 14:00.
		cfg := Config{
			Timezone:           "Europe/Belgrade",
			MorningWeekdayHour: 10,
		}
		cap := cfg.MorningCapTime(enter)
		want := time.Date(2026, 5, 19, 14, 0, 0, 0, loc)
		if !cap.Equal(want) {
			t.Fatalf("cap=%s want=%s (static fallback)", cap.Format("15:04"), want.Format("15:04"))
		}
	})

	t.Run("explicit MorningCapHour past at entry remains unchanged", func(t *testing.T) {
		cfg := Config{
			Timezone:           "Europe/Belgrade",
			MorningWeekdayHour: 10,
			MorningCapHour:     9,
		}
		cap := cfg.MorningCapTime(enter)
		want := time.Date(2026, 5, 19, 9, 0, 0, 0, loc)
		if !cap.Equal(want) {
			t.Fatalf("cap=%s want=%s (explicit cap)", cap.Format("15:04"), want.Format("15:04"))
		}
	})
}

// CheckinExpired remains in the call signature for compatibility; report copy
// does not depend on whether a check-in was answered.
func TestFormatMorningIgnoresCheckinExpiry(t *testing.T) {
	briefing := &health.BriefingResponse{Date: "2026-05-18"}
	loc, _ := time.LoadLocation("UTC")

	for _, expired := range []bool{false, true} {
		out := formatMorning(briefing, nil, "ru", loc, freshness{}, expired)
		if strings.Contains(out, "Хотите") || strings.Contains(out, "answer tomorrow") || strings.Contains(out, "ответьте") {
			t.Errorf("report must not mention an unanswered check-in:\n%s", out)
		}
	}
}

func TestFormatMorningLegacy_UsesSingleEscapedSynthesis(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")
	briefing := sampleBriefing()
	briefing.TodayGuidance = &health.DashboardTodayGuidance{
		Action:  "moderate",
		Label:   "Moderate <day>",
		Summary: "Keep effort <7 & controlled.",
		Reason:  "Fresh HRV & adequate energy.",
	}
	out := formatMorning(briefing, map[string]string{
		"SLEEP":     "legacy essay",
		"SYNTHESIS": "One <safe & aligned> explanation.",
	}, "en", loc, freshness{}, false)

	for _, want := range []string{
		"Moderate &lt;day&gt;",
		"Fresh HRV &amp; adequate energy.",
		"Keep effort &lt;7 &amp; controlled.",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("legacy morning missing escaped %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "legacy essay") {
		t.Fatalf("legacy leaf leaked into v2 morning:\n%s", out)
	}
}

func TestFormatMorning_UsesLatestNightAndSuppressesDuplicateSynthesis(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")
	briefing := sampleBriefing()
	latest := 7.93
	briefing.Sleep.LatestTotal = &latest
	briefing.Sleep.LatestDate = briefing.Date
	briefing.TodayGuidance = &health.DashboardTodayGuidance{
		Action:  "moderate",
		Label:   "Moderate",
		Summary: "Keep the day controlled.",
		Reason:  "Sleep data is still settling.",
	}

	out := formatMorning(briefing, map[string]string{
		"SYNTHESIS": "Sleep data is still settling.",
	}, "en", loc, freshness{}, false)

	if !strings.Contains(out, "7 h 56 min") || !strings.Contains(out, "2026-06-14") {
		t.Fatalf("morning report should show the latest night, got:\n%s", out)
	}
	if strings.Contains(out, "7 h 18 min") {
		t.Fatalf("morning report leaked the rolling average as last night's sleep:\n%s", out)
	}
	if strings.Contains(out, "🤖") {
		t.Fatalf("morning report repeated the rule-based reason as AI synthesis:\n%s", out)
	}
}

func TestMorningSleepContextIsCurrentDatedAndVisibleInPlainAndRich(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")
	briefing := sampleBriefing()
	hours, baseline := 7.4, 7.1
	briefing.Date = "2026-06-15"
	sleep := health.MorningReportSleep{
		ReportDate: "2026-06-15", Date: "2026-06-15", Hours: &hours,
		BaselineHours: &baseline, BaselineNights: 12, Capture: health.NightCaptureComplete,
		Assessment: health.NightDurationPlausible, Finalization: health.NightFinalFinal,
	}
	blocks := map[string]string{ai.BlockSleep: "The duration is close to your usual range."}
	plain := formatMorning(briefing, blocks, "en", loc, freshness{}, false, sleep)
	for _, want := range []string{sleep.ReportDate, "7 h 24 min", "Usual level: 7 h 6 min across 12 nights", "The duration is close to your usual range."} {
		if !strings.Contains(plain, want) {
			t.Fatalf("plain should include %q\nplain:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "preliminary") {
		t.Fatalf("complete final sleep should not mark estimates preliminary\nplain:\n%s", plain)
	}
	if !strings.Contains(plain, "Morning report — 2026-06-15") {
		t.Fatalf("explicit report date should own the header\nplain:\n%s", plain)
	}
	if strings.Index(plain, "⚡ <b>") > strings.Index(plain, "😴 Sleep") {
		t.Fatalf("decision must precede sleep\nplain:\n%s", plain)
	}
}

func TestMorningSleepIncompleteStatesHaveOneCaveatAndNoComparisonOrAIClaim(t *testing.T) {
	loc := time.UTC
	briefing := sampleBriefing()
	hours := 6.5
	cases := []struct {
		name   string
		sleep  health.MorningReportSleep
		caveat string
	}{
		{
			name:   "partial",
			sleep:  health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Hours: &hours, BaselineHours: &hours, BaselineNights: 10, Capture: health.NightCapturePartial, Assessment: health.NightDurationUnknown},
			caveat: "Sleep data are incomplete; duration may change.",
		},
		{
			name:   "unknown capture",
			sleep:  health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Hours: &hours, BaselineHours: &hours, BaselineNights: 10, Capture: health.NightCaptureUnknown, Assessment: health.NightDurationUnknown},
			caveat: "Sleep capture status is unknown.",
		},
		{
			name:   "stale",
			sleep:  health.MorningReportSleep{ReportDate: briefing.Date, Date: "2026-06-13", Hours: &hours, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalFinal},
			caveat: "No sleep data for last night yet.",
		},
		{
			name:   "missing",
			sleep:  health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Capture: health.NightCaptureUnknown, Assessment: health.NightDurationUnknown},
			caveat: "Sleep capture status is unknown.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plain := formatMorning(briefing, map[string]string{ai.BlockSleep: "Unsupported AI sleep claim."}, "en", loc, freshness{}, true, tc.sleep)
			for _, output := range []string{plain} {
				if !strings.Contains(output, tc.caveat) {
					t.Fatalf("%s output missing caveat %q:\n%s", tc.name, tc.caveat, output)
				}
				if strings.Contains(output, "Usual level") || strings.Contains(output, "Unsupported AI sleep claim") || strings.Contains(output, "technical banner") || strings.Contains(output, "deadline") {
					t.Fatalf("%s output includes comparison, sleep AI, or technical banner:\n%s", tc.name, output)
				}
			}
			if strings.Count(plain, tc.caveat) != 1 {
				t.Fatalf("%s caveat should appear once\nplain:\n%s", tc.name, plain)
			}
		})
	}
}

func TestMorningWhyOmitsAlertsWithoutPerFactorDateProvenance(t *testing.T) {
	briefing := sampleBriefing()
	briefing.Alerts = []health.Alert{{Metric: "wrist_temperature", Severity: "warning", Text: "Wrist temperature is above its rolling average."}}
	sleep := health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Capture: health.NightCaptureUnknown}
	for _, output := range []string{
		formatMorning(briefing, nil, "en", time.UTC, freshness{}, false, sleep),
	} {
		if strings.Contains(output, "Wrist temperature") || strings.Contains(output, "Why") {
			t.Fatalf("rolling-average alert without factor date/provenance must be omitted:\n%s", output)
		}
	}
}

func TestMorningDateMismatchDatesTheReadinessAndEnergyValues(t *testing.T) {
	briefing := sampleBriefing()
	currentReportDate := "2026-06-15"
	sleep := health.MorningReportSleep{ReportDate: currentReportDate, Date: currentReportDate, Capture: health.NightCaptureUnknown}
	plain := formatMorning(briefing, nil, "en", time.UTC, freshness{}, false, sleep)
	for _, output := range []string{plain} {
		if !strings.Contains(output, "As of 2026-06-14") || !strings.Contains(output, "Energy as of report · 2026-06-14") {
			t.Fatalf("older readiness/energy values need their source date:\n%s", output)
		}
	}
	if strings.Contains(plain, "Today: Moderate") {
		t.Fatalf("plain report labeled older metrics as today:\n%s", plain)
	}
}

func TestSleepDurationFormattingUsesLocalizedHoursAndMinutes(t *testing.T) {
	for _, tc := range []struct{ lang, want string }{
		{"en", "7 h 30 min"}, {"ru", "7 ч 30 мин"}, {"sr", "7 h 30 min"},
	} {
		if got := formatSleepDuration(7.5, tc.lang); got != tc.want {
			t.Errorf("%s duration = %q, want %q", tc.lang, got, tc.want)
		}
	}
}

func TestCheckinAckSavedCopyIsLocalized(t *testing.T) {
	for _, tc := range []struct{ lang, want string }{
		{"en", "Thanks, your answer was saved."},
		{"ru", "Спасибо, ответ сохранён."},
		{"sr", "Hvala, odgovor je sačuvan."},
	} {
		if got := tr(tc.lang, "checkin_ack_saved"); got != tc.want {
			t.Errorf("%s saved acknowledgement = %q, want %q", tc.lang, got, tc.want)
		}
	}
}

func TestMorningFormattersLocalizedSleepScenarios(t *testing.T) {
	type locale struct {
		code, current, partial, unknown, duration, baseline, verdict, reason, action, aiSleep string
	}
	locales := []locale{
		{"en", "Sleep for the night", "Sleep data are incomplete", "No sleep data for last night yet.", "7 h 30 min", "Usual level: 7 h across 12 nights", "Moderate", "Useful capacity, not a peak day.", "Keep the day controlled.", "Sleep duration is one useful data point."},
		{"ru", "Сон за ночь", "Данные о сне неполные", "Данных о прошедшей ночи пока нет.", "7 ч 30 мин", "Обычный уровень: 7 ч за 12 ночей", "Умеренный день", "Ресурса достаточно, но это не день для максимальной нагрузки.", "Сохраняйте умеренный темп.", "Длительность сна — лишь один показатель."},
		{"sr", "San za noć", "Podaci o snu su nepotpuni", "Podaci o protekloj noći još nisu dostupni.", "7 h 30 min", "Uobičajen nivo: 7 h tokom 12 noći", "Umeren dan", "Ima dovoljno kapaciteta, ali nije dan za maksimum.", "Držite umeren tempo.", "Trajanje sna je jedan koristan podatak."},
	}
	for _, loc := range locales {
		for _, state := range []string{"complete", "partial", "stale", "missing"} {
			t.Run(loc.code+"/"+state, func(t *testing.T) {
				briefing := sampleBriefing()
				briefing.EnergyBank.VerdictLabel = loc.verdict
				briefing.EnergyBank.VerdictReason = loc.reason
				briefing.ReadinessTip = loc.action
				hours := 7.5
				baseline := 7.0
				sleep := health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Hours: &hours, BaselineHours: &baseline, BaselineNights: 12, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalFinal}
				want := loc.current
				switch state {
				case "partial":
					sleep.Capture = health.NightCapturePartial
					sleep.Finalization = health.NightFinalProvisional
					want = loc.partial
				case "stale":
					sleep.ReportDate = "2026-06-15"
					sleep.Date = "2026-06-13"
					want = loc.unknown
				case "missing":
					sleep.Capture = health.NightCaptureUnknown
					sleep.Hours = nil
					want = loc.unknown
				}
				plain := formatMorning(briefing, map[string]string{ai.BlockSleep: loc.aiSleep}, loc.code, time.UTC, freshness{}, true, sleep)
				for _, output := range []string{plain} {
					if !strings.Contains(output, want) {
						t.Fatalf("%s %s output missing %q:\n%s", loc.code, state, want, output)
					}
					for _, localized := range []string{loc.verdict, loc.reason, loc.action} {
						if !strings.Contains(output, localized) {
							t.Fatalf("%s %s output missing localized fixture %q:\n%s", loc.code, state, localized, output)
						}
					}
					if state != "complete" && state != "partial" && strings.Contains(output, loc.aiSleep) {
						t.Fatalf("%s %s output leaked AI sleep text:\n%s", loc.code, state, output)
					}
					if state == "partial" && strings.Contains(output, loc.aiSleep) {
						t.Fatalf("%s partial output should retain its concrete data caveat without an extra generic explanation:\n%s", loc.code, output)
					}
					if state != "complete" && strings.Contains(output, loc.baseline) {
						t.Fatalf("%s %s output leaked baseline comparison:\n%s", loc.code, state, output)
					}
					if strings.Contains(output, "deadline") || strings.Contains(output, "deadline reached") {
						t.Fatalf("%s %s output leaked technical banner:\n%s", loc.code, state, output)
					}
				}
				if state == "complete" {
					if !strings.Contains(plain, loc.duration) || !strings.Contains(plain, loc.baseline) || !strings.Contains(plain, loc.aiSleep) {
						t.Fatalf("complete final sleep should use h/min and may use cached AI\nplain:\n%s", plain)
					}
				}
			})
		}
	}
}

func TestMorningSleepContextHidesStaleAIAndLabelsOlderObservation(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")
	briefing := sampleBriefing()
	hours := 6.8
	sleep := health.MorningReportSleep{ReportDate: briefing.Date, Date: "2026-06-13", Hours: &hours, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalFinal}
	blocks := map[string]string{ai.BlockSleep: "stale AI sleep text"}
	plain := formatMorning(briefing, blocks, "en", loc, freshness{}, false, sleep)
	for _, out := range []string{plain} {
		if !strings.Contains(out, "No sleep data for last night yet.") || !strings.Contains(out, "2026-06-13") || !strings.Contains(out, "6 h 48 min") {
			t.Fatalf("missing sleep should have an explicitly dated older observation: %s", out)
		}
		if strings.Contains(out, "stale AI sleep text") {
			t.Fatalf("stale AI sleep text leaked: %s", out)
		}
	}
}

func TestMorningSleepPartialAndProvisionalAreMarkedAndEscaped(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")
	briefing := sampleBriefing()
	hours := 7.2
	sleep := health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Hours: &hours, Capture: health.NightCapturePartial, Assessment: health.NightDurationUnknown}
	plain := formatMorning(briefing, map[string]string{ai.BlockSleep: "UNSAFE AI SLEEP CLAIM"}, "en", loc, freshness{}, false, sleep)
	for _, out := range []string{plain} {
		if !strings.Contains(out, "incomplete") || !strings.Contains(out, "Recorded sleep for 2026-06-14") || strings.Contains(out, "Sleep for the night") || strings.Contains(out, "UNSAFE AI SLEEP CLAIM") || strings.Contains(out, "Limited <coverage") {
			t.Fatalf("partial capture should use deterministic caveat and assessment: %s", out)
		}
	}
	if strings.Contains(plain, "&lt;coverage &amp; confidence&gt;") {
		t.Fatalf("assessment enum must not render as free text: %s", plain)
	}

	sleep.Capture = "complete"
	sleep.Finalization = "provisional"
	sleep.Assessment = health.NightDurationPlausible
	plain = formatMorning(briefing, map[string]string{ai.BlockSleep: "provisional AI"}, "ru", loc, freshness{}, false, sleep)
	if strings.Contains(plain, "предварительные") || !strings.Contains(plain, "provisional AI") {
		t.Fatalf("current recorded sleep should render analysis without calendar-finality boilerplate: %s", plain)
	}
}

func TestMorningSleepExplicitMissingAndOutlierContextNeverFallsBackToBriefingOrAI(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")
	briefing := sampleBriefing()
	legacyHours := 7.6
	briefing.Sleep.LatestDate = briefing.Date
	briefing.Sleep.LatestTotal = &legacyHours
	missing := health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Capture: health.NightCaptureUnknown, Assessment: health.NightDurationUnknown}
	blocks := map[string]string{ai.BlockSleep: "must not show"}
	plain := formatMorning(briefing, blocks, "en", loc, freshness{}, false, missing)
	if !strings.Contains(plain, "No sleep data for last night yet.") || strings.Contains(plain, "7.6 h") || strings.Contains(plain, "must not show") {
		t.Fatalf("explicit missing context must not fall through to legacy sleep or AI: %s", plain)
	}
	unknownHours := 7.6
	unknown := health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Hours: &unknownHours, Capture: health.NightCaptureUnknown, Assessment: health.NightDurationUnknown}
	plain = formatMorning(briefing, nil, "en", loc, freshness{}, false, unknown)
	if !strings.Contains(plain, "Recorded sleep for 2026-06-14") || strings.Contains(plain, "Sleep for the night") {
		t.Fatalf("unknown capture must not claim a full night: %s", plain)
	}

	hours := 10.5
	outlier := health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Hours: &hours, Capture: health.NightCaptureComplete, Assessment: health.NightDurationOutlier, Finalization: health.NightFinalFinal}
	plain = formatMorning(briefing, blocks, "sr", loc, freshness{}, false, outlier)
	if strings.Contains(plain, "neuobičajeno") || strings.Contains(plain, "must not show") {
		t.Fatalf("outlier enum should not become a user-facing certainty or AI claim: %s", plain)
	}
}

func TestMorningSleepCaveatsRemainVisibleForOlderAndMissingDurations(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")
	briefing := sampleBriefing()
	olderHours := 5.5
	cases := []struct {
		name    string
		context health.MorningReportSleep
		want    string
	}{
		{
			name: "older partial outlier",
			context: health.MorningReportSleep{
				ReportDate: briefing.Date, Date: "2026-06-13", Hours: &olderHours,
				Capture: health.NightCapturePartial, Assessment: health.NightDurationOutlier,
				Finalization: health.NightFinalProvisional,
			},
			want: "incomplete",
		},
		{
			name: "current partial without duration",
			context: health.MorningReportSleep{
				ReportDate: briefing.Date, Date: briefing.Date,
				Capture: health.NightCapturePartial, Assessment: health.NightDurationUnknown,
			},
			want: "incomplete",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plain := formatMorning(briefing, nil, "en", loc, freshness{}, false, tc.context)
			for _, out := range []string{plain} {
				if !strings.Contains(out, tc.want) || !strings.Contains(out, "incomplete") {
					t.Fatalf("capture caveat missing from selected night: %s", out)
				}
				if tc.context.Finalization == health.NightFinalProvisional && tc.context.Capture == health.NightCaptureComplete && !strings.Contains(out, "preliminary") {
					t.Fatalf("provisional caveat missing from selected night: %s", out)
				}
			}
		})
	}
}

func TestCanonicalSleepSectionSuppressesConflictingBriefingSleepReason(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")
	briefing := sampleBriefing()
	briefing.Sections[0].Summary = "Conflicting sleep duration: 3.1h from another night"
	hours := 7.4
	sleep := health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Hours: &hours, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalFinal}
	plain := formatMorning(briefing, nil, "en", loc, freshness{}, false, sleep)
	for _, out := range []string{plain} {
		if !strings.Contains(out, "7 h 24 min") || strings.Contains(out, "Conflicting sleep duration") || strings.Contains(out, "3.1h") {
			t.Fatalf("generic conflicting sleep reason leaked below canonical sleep section: %s", out)
		}
	}
}

func TestDurationOnlyFallbackDoesNotInventAnExplanation(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")
	briefing := sampleBriefing()
	hours := 7.4
	cases := []struct {
		lang string
		want string
	}{
		{"en", "Duration alone cannot show sleep quality."},
		{"ru", "По одной длительности нельзя оценить качество сна."},
		{"sr", "Samo trajanje sna ne pokazuje njegov kvalitet."},
	}
	for _, tc := range cases {
		sleep := health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Hours: &hours, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalFinal}
		plain := formatMorning(briefing, nil, tc.lang, loc, freshness{}, false, sleep)
		factAt := strings.Index(plain, "Sleep for the night")
		if tc.lang != "en" {
			factAt = strings.Index(plain, "2026-06-14")
		}
		if strings.Contains(plain, tc.want) || factAt < 0 {
			t.Fatalf("%s copy should retain the dated fact without a generic duration limit:\n%s", tc.lang, plain)
		}
		if strings.Contains(plain, "plausible range") || strings.Contains(plain, "правдоподобном диапазоне") || strings.Contains(plain, "verovatnom rasponu") {
			t.Fatalf("%s copy exposed an internal classification:\n%s", tc.lang, plain)
		}
	}
}

func TestFormatMorningLegacy_FiltersStaleReasonsBeforeCapAndShowsFreshness(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")
	briefing := sampleBriefing()
	out := formatMorning(briefing, nil, "en", loc, freshness{
		sleep:        48 * time.Hour,
		watch:        time.Hour,
		sleepKnown:   true,
		watchKnown:   true,
		sleepIsStale: true,
	}, false)

	if !strings.Contains(out, "Mixed markers") || strings.Contains(out, "Adequate sleep") {
		t.Fatalf("sleep freshness must not suppress independent recovery or expose generic sleep: %s", out)
	}
}

func sampleBriefing() *health.BriefingResponse {
	return &health.BriefingResponse{
		Date:                "2026-06-14",
		ReadinessScore:      72,
		ReadinessLabel:      "Fair",
		ReadinessToday:      70,
		ReadinessTodayLabel: "Fair",
		ReadinessTip:        "Keep the day controlled.",
		RecoveryPct:         68,
		Headline: &health.HeadlineSignal{
			Severity: "info",
			Title:    "Stable recovery",
			Detail:   "No major warning signs.",
		},
		EnergyBank: &health.EnergyBank{
			Capacity:      100,
			Current:       64,
			ActionVerdict: "moderate",
			VerdictLabel:  "Moderate",
			VerdictReason: "Useful capacity, not a peak day.",
		},
		Sleep: &health.SleepAnalysis{
			TotalAvg: 7.3,
			Sources: []health.SleepSourceSummary{
				{Source: "Apple Watch", Total: 7.3},
				{Source: "RingConn", Total: 7.0},
			},
		},
		Sections: []health.BriefingSection{
			{
				Key:     "sleep",
				Title:   "Sleep",
				Status:  "fair",
				Summary: "Adequate sleep",
				Details: []health.BriefingDetail{
					{Label: "Total", Value: "7.3h"},
				},
			},
			{
				Key:     "activity",
				Title:   "Activity",
				Status:  "good",
				Summary: "Normal load",
				Details: []health.BriefingDetail{
					{Label: "Steps", Value: "8400"},
				},
			},
			{
				Key:     "recovery",
				Title:   "Recovery",
				Status:  "fair",
				Summary: "Mixed markers",
				Details: []health.BriefingDetail{
					{Label: "HRV", Value: "42 ms"},
				},
			},
		},
		Insights: []health.Insight{{Text: "Keep tonight consistent.", Type: "positive"}},
	}
}

func TestCanonicalSleepSectionSuppressesSleepDerivedHeadlines(t *testing.T) {
	for _, headline := range []health.HeadlineSignal{
		{Key: "sleep_debt", Severity: "warning", Detail: "Conflicting headline: 3.1h"},
		{Key: "stress", Severity: "warning", Detail: "Conflicting headline: 3.1h", Metrics: []health.HeadlineMetricDelta{{Metric: "sleep_awake"}, {Metric: "resting_heart_rate"}}},
	} {
		briefing := sampleBriefing()
		briefing.Headline = &headline
		hours := 7.4
		sleep := health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Hours: &hours, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalFinal}
		for _, output := range []string{formatMorning(briefing, nil, "en", time.UTC, freshness{}, false, sleep)} {
			if !strings.Contains(output, "7 h 24 min") || strings.Contains(output, "Conflicting headline") || strings.Contains(output, "3.1h") {
				t.Fatalf("sleep-derived headline leaked: %s", output)
			}
		}
	}
}

func TestMorningPartialSleepKeepsOtherValidatedAIExplanations(t *testing.T) {
	b := sampleBriefing()
	hours := 6.0
	sleep := health.MorningReportSleep{ReportDate: b.Date, Date: b.Date, Hours: &hours, Capture: health.NightCapturePartial, Assessment: health.NightDurationUnknown, Finalization: health.NightFinalProvisional}
	steps := 5000.0
	sleep.YesterdayActivity = &health.MorningYesterdayActivity{Date: "2026-06-13", Steps: &steps}
	blocks := map[string]string{ai.BlockSleep: "unsupported sleep claim", ai.BlockRecovery: "grounded recovery explanation", ai.BlockYesterday: "grounded yesterday explanation"}
	for _, output := range []string{formatMorning(b, blocks, "ru", time.UTC, freshness{}, false, sleep)} {
		if strings.Contains(output, blocks[ai.BlockSleep]) {
			t.Fatal("partial sleep leaked AI sleep claim")
		}
		for _, key := range []string{ai.BlockRecovery, ai.BlockYesterday} {
			if !strings.Contains(output, blocks[key]) {
				t.Fatalf("missing validated %s", key)
			}
		}
	}
}

func TestMorningPreliminarySleepExplanationIsLocalizedAndGated(t *testing.T) {
	briefing := sampleBriefing()
	hours := 7.5
	base := health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Hours: &hours, Capture: health.NightCapturePartial, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional}
	cases := []struct {
		name  string
		sleep health.MorningReportSleep
		want  bool
	}{
		{"partial", base, false},
		{"complete provisional", func() health.MorningReportSleep { v := base; v.Capture = health.NightCaptureComplete; return v }(), false},
		{"unknown", func() health.MorningReportSleep { v := base; v.Assessment = health.NightDurationUnknown; return v }(), false},
		{"outlier", func() health.MorningReportSleep { v := base; v.Assessment = health.NightDurationOutlier; return v }(), false},
		{"stale", func() health.MorningReportSleep { v := base; v.Date = "2026-06-13"; return v }(), false},
	}
	for _, tc := range cases {
		for _, lang := range []string{"en", "ru", "sr"} {
			t.Run(tc.name+"/"+lang, func(t *testing.T) {
				choice := health.MorningSleepChoiceAwaitingCompletion
				caveatKey := "partial"
				if tc.name == "complete provisional" {
					choice, caveatKey = health.MorningSleepChoiceAwaitingFinalization, "provisional"
				}
				localized, _ := health.MorningSleepExplanation(choice, lang)
				caveat := morningSleepCopy(lang, caveatKey)
				blocks := map[string]string{ai.BlockSleep: localized}
				plain := formatMorning(briefing, blocks, lang, time.UTC, freshness{}, false, tc.sleep)
				for _, output := range []string{plain} {
					if strings.Contains(output, "Usual level") || strings.Contains(output, "Обычный уровень") || strings.Contains(output, "Uobičajen nivo") {
						t.Fatalf("preliminary output included baseline:\n%s", output)
					}
					if strings.Contains(output, localized) != tc.want {
						t.Fatalf("preliminary AI visibility = %v, want %v\n%s", strings.Contains(output, localized), tc.want, output)
					}
					if tc.want && (strings.Count(output, caveat) != 1 || strings.Count(output, localized) != 1) {
						t.Fatalf("AI explanation and server caveat should appear once:\n%s", output)
					}
				}
			})
		}
	}
}

func TestMorningOutlierHasDeterministicLimitationInPlainFormat(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")
	briefing := sampleBriefing()
	hours, baseline := 10.5, 7.5
	sleep := health.MorningReportSleep{ReportDate: briefing.Date, Date: briefing.Date, Hours: &hours, Capture: health.NightCaptureComplete, Assessment: health.NightDurationOutlier, Finalization: health.NightFinalFinal, BaselineHours: &baseline, BaselineNights: 14}
	for _, lang := range []string{"en", "ru", "sr"} {
		t.Run(lang, func(t *testing.T) {
			blocks := map[string]string{ai.BlockSleep: "UNSAFE_SLEEP_PROSE"}
			plain := formatMorning(briefing, blocks, lang, loc, freshness{}, false, sleep)
			for name, text := range map[string]string{"plain": plain} {
				if !strings.Contains(text, morningSleepCopy(lang, "assessment_limited")) {
					t.Fatalf("%s missing deterministic limitation: %s", name, text)
				}
				if strings.Contains(text, "UNSAFE_SLEEP_PROSE") || strings.Contains(text, morningSleepCopy(lang, "partial")) || strings.Contains(text, fmt.Sprintf(morningSleepCopy(lang, "baseline"), formatSleepDuration(baseline, lang), 14)) {
					t.Fatalf("%s contains unsupported sleep claim: %s", name, text)
				}
			}
		})
	}
}

func TestMorningReportFourDomainsUseDatedActivityAndDecisionFirst(t *testing.T) {
	b := sampleBriefing()
	b.Date = "2026-06-14"
	steps, cal, exercise := 4321.0, 123.0, 20.0
	sleep := health.MorningReportSleep{ReportDate: b.Date, Date: b.Date, Capture: health.NightCapturePartial, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional, YesterdayActivity: &health.MorningYesterdayActivity{Date: "2026-06-13", Steps: &steps, Calories: &cal, Exercise: &exercise}}
	for _, out := range []string{formatMorning(b, nil, "en", time.UTC, freshness{}, false, sleep)} {
		decision := strings.Index(out, "Moderate")
		sleepPos := strings.Index(out, "😴 Sleep")
		recovery := strings.Index(out, "Recovery today")
		energy := strings.Index(out, "Energy as of report")
		activity := strings.Index(out, "Activity yesterday")
		if decision < 0 || sleepPos < decision || recovery < sleepPos || energy < recovery || activity < energy {
			t.Fatalf("wrong order: %s", out)
		}
		for _, want := range []string{"2026-06-13", "4321", "123 kcal", "20 min"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing dated fact %q: %s", want, out)
			}
		}
		if strings.Contains(out, "8400") {
			t.Fatalf("today's undated section used as yesterday: %s", out)
		}
		if strings.Count(out, "Keep the day controlled.") != 1 {
			t.Fatalf("decision repeated: %s", out)
		}
	}
}

func TestMorningFinalCanonicalNightTakesPrecedenceOverObservedEpisode(t *testing.T) {
	b := sampleBriefing()
	hours, baseline := 7.5, 7.25
	sleep := health.MorningReportSleep{ReportDate: b.Date, Date: b.Date, Hours: &hours, BaselineHours: &baseline, BaselineNights: 12, Capture: health.NightCaptureComplete, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalFinal, Observed: &health.MorningSleepReadiness{State: "observed_stable", Hours: 6, Wake: time.Date(2026, 6, 14, 7, 0, 0, 0, time.UTC)}}
	for _, out := range []string{formatMorning(b, map[string]string{ai.BlockSleep: "Final night explanation."}, "en", time.UTC, freshness{}, false, sleep)} {
		for _, want := range []string{"7 h 30 min", "Usual level: 7 h 15 min across 12 nights", "Final night explanation."} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q: %s", want, out)
			}
		}
		if strings.Contains(out, "Observed main sleep episode") || strings.Contains(out, "full night is not yet confirmed") {
			t.Fatalf("observed fallback displaced final night: %s", out)
		}
	}
}

func TestMorningUntrackedIntervalKeepsCanonicalIncompleteCaveat(t *testing.T) {
	b := sampleBriefing()
	hours := 7.0
	sleep := health.MorningReportSleep{ReportDate: b.Date, Date: b.Date, Hours: &hours, Capture: health.NightCapturePartial, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional, Observed: &health.MorningSleepReadiness{Reason: "untracked_interval_stability"}}
	for _, out := range []string{formatMorning(b, nil, "en", time.UTC, freshness{}, false, sleep)} {
		if !strings.Contains(out, morningSleepCopy("en", "partial")) || !strings.Contains(out, morningSleepCopy("en", "untracked_stability")) {
			t.Fatalf("missing capture or stability caveat: %s", out)
		}
	}
}

// B6 (N3): the thresholds live in the macro data_freshness_v1; Go carries its
// verdicts into the banners and formats the age.
func TestFreshnessCarriesMacroVerdicts(t *testing.T) {
	f := freshnessFrom(storage.DataFreshness{
		Sleep: storage.SourceFreshness{Known: true, AgeHours: 36, SilenceHours: 36},
		Watch: storage.SourceFreshness{Known: true, Stale: true, AgeHours: 37, SilenceHours: 36},
		Phone: storage.SourceFreshness{Stale: true, SilenceHours: 24},
	})
	if f.sleepStale() || !f.watchOff() || !f.phoneOff() || f.phoneKnown || !f.watchKnown {
		t.Fatalf("verdicts not carried: %+v", f)
	}
	if got := fmtSilence(f.watch, "en"); !strings.Contains(got, "37") {
		t.Fatalf("age text %q", got)
	}
	if got := fmtSilence(freshnessFrom(storage.DataFreshness{Sleep: storage.SourceFreshness{Known: true, AgeHours: 50}}).sleep, "en"); !strings.Contains(got, "2") {
		t.Fatalf("days text %q", got)
	}
}

func TestPartialNightAIProseSkippedWhenObservedRunIsShown(t *testing.T) {
	hours, deep := 5.61, 50
	b := &health.BriefingResponse{Date: "2026-12-07"}
	sleep := func(observed bool) *health.MorningReportSleep {
		s := &health.MorningReportSleep{ReportDate: "2026-12-07", Date: "2026-12-07", Hours: &hours, Capture: health.NightCapturePartial, Assessment: health.NightDurationPlausible, Finalization: health.NightFinalProvisional,
			Episode: &health.MorningSleepEpisode{StageStatus: "recorded", AsleepMinutes: 337, DeepMinutes: &deep}}
		if observed {
			s.Observed = &health.MorningSleepReadiness{State: health.MorningSleepObservedStable, Hours: 3.2, Wake: time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)}
		}
		return s
	}
	blocks := map[string]string{ai.BlockSleep: "A calm stretch of deeper sleep so far."}
	if view := buildMorningSleepView(b, blocks, sleep(false), "en"); view.explanation != blocks[ai.BlockSleep] {
		t.Fatalf("partial night with stages must use the AI prose: %q", view.explanation)
	}
	if view := buildMorningSleepView(b, blocks, sleep(true), "en"); view.explanation == blocks[ai.BlockSleep] || view.explanationAI {
		t.Fatalf("observed run is shown: canonical partial prose must not attach: %+v", view)
	}
}
