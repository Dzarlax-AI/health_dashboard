package screens

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	api "health-receiver/internal/api"
	"health-receiver/internal/health"
)

func TestTodayComposedGolden(t *testing.T) {
	const day = "2026-12-11"
	in := TodayInput{Lang: "ru", GeneratedAt: now, Briefing: health.BriefingResponse{
		Date: day, Today: day,
		EnergyBank:  &health.EnergyBank{Current: 62, Flags: []string{"missing_sleep_input"}, ValueDate: "2026-12-10", MorningLevel: i(77), ExplanationKey: "energy"},
		RecoveryPct: 72, ReadinessExplanationKey: "readiness",
		LoadLatest:     &health.DatedValue{Value: 146.4, Date: day},
		DaySignals:     &health.DaySignals{Date: day, StressState: "index", StressElevated: true},
		LatestNightHRV: &health.LatestNightValue{Value: 45.2, NightDate: day},
		LatestNightHR:  &health.LatestNightValue{Value: 52, NightDate: "2026-12-10"},
		ReadinessExplanation: &health.ReadinessExplanation{Date: day, Status: health.ExplanationStatusCalculated, Components: []health.ExplanationComponent{
			{Key: "hrv", Points: 5.24}, {Key: "rhr", Points: -3}, {Key: "sleep", Points: 1}}},
		SleepQuality:            &health.SleepQualityBreakdown{ScorePct: i(82), Confidence: health.SleepQualityConfidenceFinal, ExplanationKey: "sleep_score"},
		SleepTile:               &health.SleepTile{Mode: "duration", Value: 7.2, Date: "2026-12-10"},
		SleepDurationComparison: &health.SleepDurationComparison{WakeDate: "2026-12-10", DurationMinutes: i(432), ExplanationKey: "sleep_duration"},
		Alerts:                  []health.Alert{{Severity: "warning", Text: "Частота дыхания выше обычной."}},
	}, Insights: api.TodayInsightsResponse{
		DailyInsightSnapshot: &health.DailyInsightSnapshot{Date: day},
		Verdict:              &health.InsightVerdict{State: "preliminary", Title: "Умеренная нагрузка", Badge: "Предварительно", Reason: "Данные сна ещё поступают.", AssessedLabel: "Оценка утром", Action: &health.InsightAction{Text: "Начните день с прогулки."}},
		Evening:              &health.InsightEvening{Text: "Время сна около 23:00."},
		Findings:             []health.InsightFinding{{Text: "Пульс выше обычного", Detail: "Утреннее измерение", Kind: "signal", Destination: health.DailyInsightDestination{Kind: "section", ID: "recovery"}}},
		Lines:                []health.InsightFinding{{Text: "Вариабельность растёт", Kind: "trend_positive", ExplanationKey: "hrv"}},
		Monitor: []health.InsightMonitorTile{
			{Key: "resting_hr", Label: "Пульс покоя", Value: f(62), ValueText: "62 уд/мин", UsualLow: f(52), UsualHigh: f(58), RangeText: "Обычно 52–58 уд/мин", State: "above", StateLabel: "Выше обычного", Adverse: true, AsOf: day, ExplanationKey: "resting_hr"},
			{Key: "wrist_temp", Label: "Температура запястья", Value: f(0.2), Unit: "°C", State: "usual", StateLabel: "Как обычно", UsualLow: f(-0.3), UsualHigh: f(0.3), AsOf: day, Note: "Ночью"},
		},
	}}
	for _, version := range []int{4, 5} {
		variant := in
		variant.Catalog = version
		current := BuildToday(variant)
		if err := current.ValidateCatalog(version); err != nil {
			t.Fatal(err)
		}
		assertScreenGolden(t, current, fmt.Sprintf("v%d_today_composed.json", version))
	}
	view := BuildToday(in)
	if err := view.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids(view), []string{"today.stress", "today.verdict", "today.night", "today.findings", "today.monitor", "today.alerts", "today.insight"}) {
		t.Fatalf("block order %v", ids(view))
	}
	ring := view.Hero.RingRow.Items[0]
	if ring.ValueText != "62" || ring.Fraction == nil || *ring.Fraction != 0.62 || ring.AsOf != "2026-12-10" || ring.Action == nil || ring.Action.Date != day {
		t.Fatalf("held energy %+v", ring)
	}
	load := view.Hero.RingRow.Items[1]
	if load.ID != "activity" || load.ValueText != "146%" || load.Fraction == nil || *load.Fraction != 1 || load.Caption != "больше обычного" || load.Title != "Нагрузка сегодня" {
		t.Fatalf("load above a usual day %+v", load)
	}
	assertNoPlaceholders(t, view)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(view); err != nil {
		t.Fatal(err)
	}
	const path = "../api/testdata/screens/v2_today_composed.json"
	if os.Getenv("UPDATE_SCREEN_FIXTURES") == "1" {
		if err := os.WriteFile(path, out.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, out.Bytes()) {
		t.Fatal("Today screen differs from the composed fixture")
	}
}

func todayNightRows(t *testing.T, v api.ScreenView) []api.ScreenListRow {
	t.Helper()
	for _, b := range v.Blocks {
		if b.ID == "today.night" {
			return b.List.Rows
		}
	}
	return nil
}

func TestTodayMissingAndDatedValues(t *testing.T) {
	const day = "2026-12-11"
	in := TodayInput{Lang: "sr", GeneratedAt: now, Briefing: health.BriefingResponse{Date: day, ReadinessScore: 80}}
	v := BuildToday(in)
	if err := v.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	if len(v.Hero.RingRow.Items) != 3 {
		t.Fatal("three rings expected")
	}
	for _, ring := range v.Hero.RingRow.Items {
		if ring.ValueText != "—" || ring.Fraction != nil || ring.AsOf != "" || ring.Action != nil {
			t.Errorf("missing ring %+v", ring)
		}
	}
	if !slices.Equal(ids(v), []string{"today.monitor", "today.insight"}) || v.Blocks[0].Text == nil {
		t.Fatalf("empty layout %+v", v.Blocks)
	}
	const older = "2026-12-08"
	in.Briefing.ReadinessLatest = &health.DatedValue{Value: 0, Date: older}
	in.Briefing.EnergyLatest = &health.DatedValue{Value: 43, Date: older}
	in.Briefing.LoadLatest = &health.DatedValue{Value: 100.4, Date: older}
	in.Briefing.SleepQuality = &health.SleepQualityBreakdown{ScorePct: i(90), Confidence: "final", ExplanationKey: "sleep_score"}
	v = BuildToday(in)
	if err := v.ValidateCatalog(2); err != nil {
		t.Fatal(err)
	}
	rings := v.Hero.RingRow.Items
	if rings[0].ValueText != "43" || rings[0].Fraction == nil || *rings[0].Fraction != 0.43 || rings[0].AsOf != older {
		t.Fatalf("energy %+v", rings[0])
	}
	// 100.4 rounds to a usual day: not "above usual".
	if rings[1].ValueText != "100%" || rings[1].AsOf != older || rings[1].Caption != "od uobičajenog dana" || rings[1].Title == "Opterećenje danas" {
		t.Fatalf("load %+v", rings[1])
	}
	rows := todayNightRows(t, v)
	if rings[2].ValueText != "90" || rings[2].AsOf != day || rings[2].Title != "Kvalitet sna" {
		t.Fatalf("sleep score %+v", rings[2])
	}
	// A measured 0 is a value; only a missing one has no row.
	if len(rows) != 1 || rows[0].ValueText != "0 od 100" || rows[0].AsOf != older {
		t.Fatalf("night rows %+v", rows)
	}
	in.Briefing.SleepQuality = &health.SleepQualityBreakdown{Confidence: "missing"}
	in.Briefing.SleepScoreLatest = &health.DatedValue{Value: 77, Date: older}
	if r := BuildToday(in).Hero.RingRow.Items[2]; r.ValueText != "77" || r.AsOf != older || r.Title == "Kvalitet sna" || r.Action != nil {
		t.Fatalf("older sleep score %+v", r)
	}
}

func TestTodayStressOnlyWhenElevatedToday(t *testing.T) {
	const day = "2026-12-11"
	for name, c := range map[string]struct {
		s    *health.DaySignals
		want bool
	}{
		"none":      {nil, false},
		"accruing":  {&health.DaySignals{Date: day, StressState: "accruing"}, false},
		"usual":     {&health.DaySignals{Date: day, StressState: "index"}, false},
		"elevated":  {&health.DaySignals{Date: day, StressState: "index", StressElevated: true}, true},
		"yesterday": {&health.DaySignals{Date: "2026-12-10", StressState: "index", StressElevated: true}, false},
	} {
		v := BuildToday(TodayInput{Catalog: 5, GeneratedAt: now, Briefing: health.BriefingResponse{Date: day, Today: day, DaySignals: c.s}})
		if slices.Contains(ids(v), "today.stress") != c.want {
			t.Errorf("%s: %v", name, ids(v))
		}
	}
}

func TestTodayNightContributionBelongsToItsNight(t *testing.T) {
	const day = "2026-12-11"
	b := health.BriefingResponse{Date: day, Today: day,
		LatestNightHRV: &health.LatestNightValue{Value: 45, NightDate: "2026-12-09"},
		LatestNightHR:  &health.LatestNightValue{Value: 52, NightDate: day},
		ReadinessExplanation: &health.ReadinessExplanation{Date: day, Status: health.ExplanationStatusCalculated,
			Components: []health.ExplanationComponent{{Key: "hrv", Points: 5}, {Key: "rhr", Points: -3}}},
		SleepDurationComparison: &health.SleepDurationComparison{WakeDate: day, DurationMinutes: i(432), Finalization: health.NightFinalProvisional},
	}
	v := BuildToday(TodayInput{Catalog: 5, Lang: "en", GeneratedAt: now, Briefing: b})
	if err := v.ValidateCatalog(5); err != nil {
		t.Fatal(err)
	}
	rows := todayNightRows(t, v)
	if len(rows) != 3 || rows[1].Subtitle != "" || rows[1].AsOf != "2026-12-09" || rows[2].Subtitle != "To recovery: -3.0" {
		t.Fatalf("%+v", rows)
	}
	if v.Blocks[slices.Index(ids(v), "today.night")].State != api.ScreenStatePreliminary {
		t.Fatal("a provisional night is preliminary")
	}
}

func TestTodayHeldEnergyWithoutValueDate(t *testing.T) {
	const day = "2026-12-11"
	view := BuildToday(TodayInput{Briefing: health.BriefingResponse{
		Date:         day,
		EnergyBank:   &health.EnergyBank{Current: 62, Flags: []string{"missing_sleep_input"}, ExplanationKey: "energy"},
		EnergyLatest: &health.DatedValue{Value: 43, Date: "2026-12-10"},
	}})
	ring := view.Hero.RingRow.Items[0]
	if ring.ValueText != "—" || ring.Fraction != nil || ring.AsOf != "" || ring.Action == nil || ring.Action.Key != "energy" || ring.Action.Date != day {
		t.Fatalf("held energy without published value: %+v", ring)
	}
}

func TestTodayDelayedMorningAndCorrection(t *testing.T) {
	b := health.BriefingResponse{Date: "2026-12-07", RecoveryPct: 90,
		ReadinessServing: &health.ReadinessServingState{Status: "stale"},
		ReadinessLatest:  &health.DatedValue{Date: "2026-12-06", Value: 0},
		EnergyBank:       &health.EnergyBank{Current: 44, ValueDate: "2026-12-05", Flags: []string{"missing_sleep_input"}}}
	v := BuildToday(TodayInput{Briefing: b})
	ring, recovery := v.Hero.RingRow.Items[0], todayNightRows(t, v)[0]
	if ring.ValueText != "44" || ring.AsOf != "2026-12-05" || recovery.ValueText != "0 of 100" || recovery.AsOf != "2026-12-06" {
		t.Fatal("incorrect dated fallback")
	}
	b.ReadinessServing.Status = "fresh"
	b.ReadinessToday = 65
	recovery = todayNightRows(t, BuildToday(TodayInput{Briefing: b}))[0]
	if recovery.ValueText != "65 of 100" || recovery.AsOf != b.Date {
		t.Fatal("late correction missing")
	}
}

func TestTodayCatalog4PartialToFinal(t *testing.T) {
	const date = "2026-12-14"
	in := TodayInput{Lang: "ru", GeneratedAt: now, Briefing: health.BriefingResponse{
		Date: date, EnergyBank: &health.EnergyBank{Current: 0, Flags: []string{"activity_pending"}},
		ReadinessServing: &health.ReadinessServingState{Status: health.ReadinessServingFresh}, ReadinessConfidence: health.ReadinessConfidenceProvisional, ReadinessToday: 71,
		SleepQuality: &health.SleepQualityBreakdown{ScorePct: i(80), Confidence: health.SleepQualityConfidencePartial},
	}, Insights: api.TodayInsightsResponse{Verdict: &health.InsightVerdict{State: "ready", Title: "Сегодня"}}}
	for _, c := range []int{2, 3, 4} {
		in.Catalog = c
		v := BuildToday(in)
		if err := v.ValidateCatalog(c); err != nil {
			t.Fatal(err)
		}
		if (ids(v)[1] == "today.insight") != (c == 4) {
			t.Fatal(ids(v))
		}
		for _, j := range []int{0, 2} {
			if r := v.Hero.RingRow.Items[j]; (r.Caption == "Неполные данные") != (c == 4) || r.Fraction == nil || r.AsOf != date {
				t.Fatalf("catalog %d: %+v", c, r)
			}
		}
		if night := v.Blocks[slices.Index(ids(v), "today.night")]; night.State != api.ScreenStatePreliminary {
			t.Fatalf("catalog %d: night %+v", c, night)
		}
	}
	in.Briefing.ReadinessConfidence = health.ReadinessConfidenceFinal
	in.Briefing.SleepQuality.Confidence = health.SleepQualityConfidenceFinal
	in.Briefing.EnergyBank.Flags = nil
	v := BuildToday(in)
	for _, j := range []int{0, 2} {
		if r := v.Hero.RingRow.Items[j]; r.Caption == "Неполные данные" || r.Fraction == nil {
			t.Fatal(r)
		}
	}
	if v.Blocks[slices.Index(ids(v), "today.night")].State != "" {
		t.Fatal("final night is not preliminary")
	}
}

func TestTodayNormCard(t *testing.T) {
	in := TodayInput{Lang: "en", GeneratedAt: now, Briefing: health.BriefingResponse{Date: "2026-12-14"},
		Insights: api.TodayInsightsResponse{Verdict: &health.InsightVerdict{State: "ready", Title: "Today"},
			NormChange: &health.NormChange{Date: "2026-12-13", Direction: "up", Title: "Norm", Text: "Grown", Steps: "From 8,000 to 10,600"}}}
	for _, c := range []int{2, 3, 4, 5} {
		in.Catalog = c
		v := BuildToday(in)
		if err := v.ValidateCatalog(c); err != nil {
			t.Fatal(err)
		}
		b := v.Blocks[slices.Index(ids(v), "today.norm")]
		if b.Callout == nil || b.Callout.Body != "Grown" || !slices.Equal(b.Callout.Lines, []string{"From 8,000 to 10,600"}) {
			t.Fatalf("catalog %d: %+v", c, b)
		}
	}
}

// The first upload of the day: the screen keeps the date of the latest day, and
// no value or sign of that day is presented as today's.
func TestTodayEarlierDayIsDated(t *testing.T) {
	const earlier, today = "2026-12-10", "2026-12-11"
	view := BuildToday(TodayInput{Catalog: 5, Lang: "ru", GeneratedAt: now, Briefing: health.BriefingResponse{
		Date: earlier, Today: today,
		EnergyBank:   &health.EnergyBank{Current: 62},
		LoadLatest:   &health.DatedValue{Value: 80, Date: earlier},
		DaySignals:   &health.DaySignals{Date: earlier, StressElevated: true},
		SleepQuality: &health.SleepQualityBreakdown{ScorePct: i(82), Confidence: health.SleepQualityConfidenceFinal},
	}, Insights: api.TodayInsightsResponse{
		DailyInsightSnapshot: &health.DailyInsightSnapshot{Date: earlier},
		Verdict:              &health.InsightVerdict{State: "updating", Title: "Считаем"},
	}})
	if err := view.ValidateCatalog(5); err != nil {
		t.Fatal(err)
	}
	if view.Date != earlier || view.Hero.AsOf != earlier || slices.Contains(ids(view), "today.stress") {
		t.Fatalf("date %s blocks %v", view.Date, ids(view))
	}
	for _, r := range view.Hero.RingRow.Items {
		if r.AsOf != earlier || !strings.Contains(r.Title, "10 ") || strings.Contains(r.Title, "сегодня") || strings.Contains(r.Title, "сейчас") {
			t.Fatalf("ring %s: %q as of %s", r.ID, r.Title, r.AsOf)
		}
	}
}
