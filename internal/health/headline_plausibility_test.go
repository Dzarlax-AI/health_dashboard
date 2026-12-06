package health

import (
	"regexp"
	"strings"
	"testing"
)

// headlineFixture builds 21 calendar days with steady RHR/HRV/sleep and lets
// the caller override the latest two days (offset 0 = LastDate).
func headlineFixture(rhrToday, rhrYesterday, hrvToday, sleepToday float64) RawMetrics {
	var days []alignedFixtureDay
	for offset := 0; offset < 21; offset++ {
		night := watchNight(offset, 7.4+float64(offset%3)*0.1, fp(0.3))
		night.RHR = fp(56 + float64(offset%3))
		night.HRV = fp(48 + float64(offset%4))
		night.Steps = fp(8000)
		switch offset {
		case 0:
			night.RHR, night.HRV = fp(rhrToday), fp(hrvToday)
			night.Sleep, night.Core = fp(sleepToday), fp(sleepToday-2.5)
		case 1:
			night.RHR = fp(rhrYesterday)
		}
		days = append(days, night)
	}
	return readerMetrics("2026-11-20", days)
}

func TestHeadlineRejectsImplausibleOvernightDrop(t *testing.T) {
	// A 22% resting-heart-rate drop overnight is an artifact, not news.
	d := headlineFixture(44, 57, 49, 7.5)
	if h := detectMaxDeviation(d, GetStrings("en")); h != nil {
		t.Fatalf("implausible RHR drop produced a headline: %+v", h)
	}
}

// A flat usual level has zero variance, so the z-score is 0. A fall from
// 60 to 44 bpm is still implausible and must not read as a stable day.
func TestHeadlineFlatBaselineImplausibleDropIsNotStable(t *testing.T) {
	var days []alignedFixtureDay
	for offset := 0; offset < 21; offset++ {
		night := watchNight(offset, 7.4+float64(offset%3)*0.1, fp(0.3))
		night.RHR = fp(60)
		night.HRV = fp(48 + float64(offset%4))
		night.Steps = fp(8000)
		if offset == 0 {
			night.RHR = fp(44)
		}
		days = append(days, night)
	}
	d := readerMetrics("2026-11-20", days)
	for _, lang := range []string{"en", "ru", "sr"} {
		if h := computeHeadline(d, GetStrings(lang)); h != nil && (h.Key == "stable" || h.Key == "single_deviation") {
			t.Fatalf("%s headline = %+v, want none for an implausible flat-baseline drop", lang, h)
		}
	}
}

func TestHeadlineIgnoresOrdinaryNoise(t *testing.T) {
	// One beat above usual is within the day-to-day wobble.
	d := headlineFixture(58, 57, 49, 7.5)
	h := detectMaxDeviation(d, GetStrings("en"))
	if h == nil || h.Key != "stable" {
		t.Fatalf("headline = %+v, want stable", h)
	}
}

func TestHeadlineReportsPlausibleMeaningfulChange(t *testing.T) {
	// +7 bpm (about 12%) against a steady usual level is a real signal.
	d := headlineFixture(64, 60, 49, 7.5)
	for _, lang := range []string{"en", "ru", "sr"} {
		h := detectMaxDeviation(d, GetStrings(lang))
		if h == nil || h.Key != "single_deviation" || len(h.Metrics) != 1 || h.Metrics[0].Metric != "resting_heart_rate" {
			t.Fatalf("%s headline = %+v, want RHR deviation", lang, h)
		}
		t.Logf("%s: %s | %s", lang, h.Title, h.Detail)
		if regexp.MustCompile(`\d[.,]\d`).MatchString(h.Detail) {
			t.Fatalf("%s detail shows a raw float: %q", lang, h.Detail)
		}
		if h.Severity == "warning" && !strings.HasSuffix(strings.TrimSpace(h.Detail), ".") {
			t.Fatalf("%s warning detail does not end with an action sentence: %q", lang, h.Detail)
		}
	}
}

func TestHeadlineDeviationBounds(t *testing.T) {
	for _, tc := range []struct {
		name       string
		delta      HeadlineMetricDelta
		previous   float64
		meaningful bool
		plausible  bool
	}{
		{"rhr small z", HeadlineMetricDelta{Metric: "resting_heart_rate", Value: 58, Baseline: 57, DeltaAbs: 1, DeltaPct: 1.8, ZScore: 0.8}, 57, false, true},
		{"rhr below floor", HeadlineMetricDelta{Metric: "resting_heart_rate", Value: 59, Baseline: 57, DeltaAbs: 2, DeltaPct: 3.5, ZScore: 2}, 57, false, true},
		{"rhr real change", HeadlineMetricDelta{Metric: "resting_heart_rate", Value: 64, Baseline: 57, DeltaAbs: 7, DeltaPct: 12.3, ZScore: 3}, 60, true, true},
		{"rhr too far from usual", HeadlineMetricDelta{Metric: "resting_heart_rate", Value: 44, Baseline: 57, DeltaAbs: -13, DeltaPct: -22.8, ZScore: -6}, 57, true, false},
		{"rhr overnight jump", HeadlineMetricDelta{Metric: "resting_heart_rate", Value: 65, Baseline: 57, DeltaAbs: 8, DeltaPct: 14, ZScore: 4}, 52, true, false},
		{"hrv halving", HeadlineMetricDelta{Metric: "heart_rate_variability", Value: 18, Baseline: 50, DeltaAbs: -32, DeltaPct: -64, ZScore: -5}, 49, true, false},
		{"sleep under a third", HeadlineMetricDelta{Metric: "sleep_total", Value: 2, Baseline: 7.5, DeltaAbs: -5.5, DeltaPct: -73, ZScore: -6}, 7.4, true, false},
		{"sleep short but real", HeadlineMetricDelta{Metric: "sleep_total", Value: 5.5, Baseline: 7.5, DeltaAbs: -2, DeltaPct: -26.7, ZScore: -3}, 7.2, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := headlineDeviationMeaningful(tc.delta); got != tc.meaningful {
				t.Errorf("meaningful = %v, want %v", got, tc.meaningful)
			}
			if got := headlineDeviationPlausible(tc.delta, tc.previous); got != tc.plausible {
				t.Errorf("plausible = %v, want %v", got, tc.plausible)
			}
		})
	}
}
