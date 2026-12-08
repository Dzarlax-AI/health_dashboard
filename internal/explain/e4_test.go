package explain

import (
	"strings"
	"testing"

	"health-receiver/internal/health"
)

var energyReasons = map[string]string{
	"en": "Your body is still recovering, so keep the effort low.",
	"ru": "Организм ещё восстанавливается, поэтому нагрузку лучше снизить.",
	"sr": "Telo se još oporavlja, pa je bolje smanjiti napor.",
}

func energyCase(name string, e health.EnergyExplanation) v2Case {
	return v2Case{
		name: "energy_" + name,
		present: func(t *testing.T, lang string) ExplanationView {
			local := e
			if local.VerdictReason != "" {
				local.VerdictReason = energyReasons[lang]
			}
			return PresentEnergy(local, nil, lang)
		},
		source: func(t *testing.T) any { return e },
		// 8 hours of pulse is in the wording of one note.
		extra: []string{"8"},
	}
}

func vitalCase(key, name string, build func(t *testing.T) health.ReadinessExplanation) v2Case {
	return v2Case{
		name:    key + "_" + name,
		present: func(t *testing.T, lang string) ExplanationView { return PresentVital(key, build(t), nil, lang) },
		source:  func(t *testing.T) any { return build(t) },
	}
}

func sleepScoreCase(name string, q *health.SleepQualityBreakdown) v2Case {
	return v2Case{
		name:    "sleep_score_" + name,
		present: func(t *testing.T, lang string) ExplanationView { return PresentSleepScore("2026-12-05", q, nil, lang) },
		source:  func(t *testing.T) any { return q },
	}
}

func f64(v float64) *float64 { return &v }

// withRHR turns the g1 fixture into one with a calculated resting heart rate
// component: today 61, usual 56 with a spread of 3, so higher than usual.
func withRHR(t *testing.T) health.ReadinessExplanation {
	e := loadReadiness(t, "g1")
	for i := range e.Inputs {
		switch e.Inputs[i].Key {
		case "rhr_today":
			e.Inputs[i].Value = f64(61)
		}
	}
	e.Inputs = append(e.Inputs, health.ExplanationInput{Key: "rhr_recent7_mean", Value: f64(58), Unit: "bpm", Window: "7d", N: 7})
	for i := range e.Baselines {
		if e.Baselines[i].Key == "rhr" {
			e.Baselines[i] = health.ExplanationBaseline{Key: "rhr", Center: f64(56), Spread: f64(3), N: 23, Window: "days_8_30", State: "valid"}
		}
	}
	e.Components = append(e.Components, health.ExplanationComponent{Key: "rhr", Z: 1.4, Points: -4.2, ZTerms: []health.ExplanationZTerm{
		{Key: "today_vs_baseline", Z: 1.7, Coefficient: -0.6}, {Key: "recent7_vs_baseline", Z: 0.7, Coefficient: -0.4},
	}})
	var lim []health.ExplanationLimitation
	for _, l := range e.Limitations {
		if l.Component != "rhr" {
			lim = append(lim, l)
		}
	}
	e.Limitations = lim
	return e
}

func e4Cases() []v2Case {
	three, twenty := 3, 20
	return []v2Case{
		energyCase("scored", health.NewEnergyExplanation("2026-12-05", &health.EnergyBank{
			Capacity: 61, Current: 41, DisplayBand: "medium", DrainSoFar: 20, MorningLevel: intp(0), ActionVerdict: "active_recovery",
			VerdictReason: "Your body is still recovering, so keep the effort low.",
			Flags:         []string{"calibration_warmup", "sustained_load", "backfilled"}, HRVZRaw: -0.8,
		}, &twenty, map[string]float64{"sleep_total_h": 6.4, "sleep_quality": 0.72, "active_kcal": 540, "sustained_hr_load_z": 3.5})),
		energyCase("neutral", health.NewEnergyExplanation("2026-12-05", &health.EnergyBank{
			Capacity: 70, Current: 55, DisplayBand: "medium", DrainSoFar: 15, MorningLevel: intp(0), ActionVerdict: "moderate", Flags: []string{"imputed_sleep", "data_accruing"},
		}, &three, nil)),
		energyCase("high_bank_recovery", health.NewEnergyExplanation("2026-12-05", &health.EnergyBank{
			Capacity: 90, Current: 80, DisplayBand: "good", DrainSoFar: 10, MorningLevel: intp(0), ActionVerdict: "active_recovery",
			VerdictReason: "Your body is still recovering, so keep the effort low.", HRVZRaw: -0.6,
		}, nil, nil)),
		energyCase("low_bank_recovery", health.NewEnergyExplanation("2026-12-05", &health.EnergyBank{
			Capacity: 50, Current: 25, DisplayBand: "low", DrainSoFar: 25, ActionVerdict: "active_recovery",
			VerdictReason: "Your body is still recovering, so keep the effort low.",
		}, nil, nil)),
		energyCase("high_bank_moderate", health.NewEnergyExplanation("2026-12-05", &health.EnergyBank{
			Capacity: 90, Current: 80, DisplayBand: "good", DrainSoFar: 10, ActionVerdict: "moderate",
		}, nil, nil)),
		energyCase("missing_data", health.NewEnergyExplanation("2026-12-05", nil, nil, nil)),
		vitalCase(KeyRestingHR, "scored", withRHR),
		vitalCase(KeyRestingHR, "neutral", func(t *testing.T) health.ReadinessExplanation { return loadReadiness(t, "g4") }),
		vitalCase(KeyRestingHR, "missing_data", func(t *testing.T) health.ReadinessExplanation {
			// Enough history, but nothing recorded for today.
			e := loadReadiness(t, "g2")
			for i := range e.Baselines {
				if e.Baselines[i].Key == "rhr" {
					e.Baselines[i] = health.ExplanationBaseline{Key: "rhr", Center: f64(56), Spread: f64(3), N: 23, Window: "days_8_30", State: "valid"}
				}
			}
			return e
		}),
		vitalCase(KeyHRV, "scored", func(t *testing.T) health.ReadinessExplanation { return loadReadiness(t, "g1") }),
		vitalCase(KeyHRV, "neutral", func(t *testing.T) health.ReadinessExplanation {
			e := loadReadiness(t, "g1")
			e.Components = e.Components[1:] // no HRV component
			for i := range e.Baselines {
				if e.Baselines[i].Key == "hrv" {
					e.Baselines[i].State, e.Baselines[i].Center, e.Baselines[i].Spread, e.Baselines[i].N = "insufficient_observations", nil, nil, 6
				}
			}
			e.Inputs[0].Quality = "provisional"
			return e
		}),
		vitalCase(KeyHRV, "missing_data", func(t *testing.T) health.ReadinessExplanation { return loadReadiness(t, "g2") }),
		sleepScoreCase("scored", &health.SleepQualityBreakdown{ScorePct: intp(66), DurationPct: 88, ContinuityPct: intp(81), StructurePct: intp(93), Confidence: health.SleepQualityConfidenceFinal}),
		sleepScoreCase("provisional", &health.SleepQualityBreakdown{ScorePct: intp(48), DurationPct: 90, ContinuityPct: intp(70), StructurePct: intp(76), Confidence: health.SleepQualityConfidenceLow}),
		sleepScoreCase("neutral", &health.SleepQualityBreakdown{DurationPct: 94, Confidence: health.SleepQualityConfidencePartial}),
		sleepScoreCase("missing_data", &health.SleepQualityBreakdown{Confidence: health.SleepQualityConfidenceMissing}),
	}
}

func TestE4Statuses(t *testing.T) {
	for _, c := range e4Cases() {
		for _, lang := range langs {
			v := c.present(t, lang)
			if v.Status == "" || v.Key == "" || v.RuleVersion == "" {
				t.Errorf("%s/%s: incomplete envelope %+v", c.name, lang, v)
			}
		}
	}
}

func TestEnergyEquationOnlyWhenNumbersAddUp(t *testing.T) {
	// Capacity stops at 100, so 100 - 25 != 70: no equation is drawn.
	e := health.NewEnergyExplanation("2026-12-05", &health.EnergyBank{Capacity: 100, Current: 70, DisplayBand: "good", DrainSoFar: 25, ActionVerdict: "moderate"}, nil, nil)
	for _, b := range PresentEnergy(e, nil, "en").Blocks {
		if b.Type == BlockEquation {
			t.Fatalf("equation shown for numbers that do not add up: %+v", b)
		}
	}
}

func TestVitalsUseTheReadinessBaseline(t *testing.T) {
	e := withRHR(t)
	for _, lang := range langs {
		texts := NewTexts(nil, lang)
		v := PresentVital(KeyRestingHR, e, nil, lang)
		var shown string
		for _, b := range v.Blocks {
			for _, it := range b.Items {
				if strings.Contains(it.Label, texts.presentationName("resting_heart_rate")) && strings.Contains(it.Text, "56") {
					shown = it.Text
				}
			}
		}
		want := texts.Fill("readiness.baseline_value", map[string]string{"center": "56,0", "spread": "3,0", "n": "23"})
		if lang == "en" {
			want = texts.Fill("readiness.baseline_value", map[string]string{"center": "56.0", "spread": "3.0", "n": "23"})
		}
		if shown != want {
			t.Errorf("%s: usual level %q, readiness shows %q", lang, shown, want)
		}
	}
}

func TestVitalSummaryDirection(t *testing.T) {
	texts := NewTexts(nil, "en")
	// Higher resting heart rate is the "tired" sentence and a lighter day.
	v := PresentVital(KeyRestingHR, withRHR(t), nil, "en")
	if got := v.Blocks[0]; got.Text != texts.Get("presentation.so_what.resting_heart_rate.higher") || got.Tone != ToneWarning || got.Action != texts.actionText("rest_day") {
		t.Errorf("higher resting heart rate: %+v", got)
	}
	// Higher HRV is the good direction.
	v = PresentVital(KeyHRV, loadReadiness(t, "g1"), nil, "en")
	if got := v.Blocks[0]; got.Text != texts.Get("presentation.so_what.heart_rate_variability.higher") || got.Tone != TonePositive {
		t.Errorf("higher HRV: %+v", got)
	}
}

// A value of the current day is still refined (the monitor tile says "partial
// day so far"): the explanation shows it without the usual-level verdict or the
// comparison sentence; the effect on the recovery score stays as the readiness
// explanation has it.
func TestVitalPartialDayHasNoVerdict(t *testing.T) {
	for _, lang := range langs {
		texts := NewTexts(nil, lang)
		full := PresentVital(KeyRestingHR, withRHR(t), nil, lang)
		v := PresentVitalPartialDay(KeyRestingHR, withRHR(t), nil, lang)
		if v.Value.Text != full.Value.Text || v.Value.Text == "—" || v.Value.Band != "" {
			t.Fatalf("%s: value %+v, want the number %q without a band", lang, v.Value, full.Value.Text)
		}
		want := texts.Get("presentation.phrase.partial_day")
		if want == "" || want == "presentation.phrase.partial_day" {
			t.Fatalf("%s: partial_day phrase missing", lang)
		}
		if got := v.Blocks[0]; got.Text != want || got.Tone != ToneInfo || got.Action != "" {
			t.Errorf("%s: partial summary %+v", lang, got)
		}
		contributions := 0
		for _, b := range v.Blocks {
			for _, state := range []string{"higher", "lower", "usual"} {
				if so := texts.Get("presentation.so_what.resting_heart_rate." + state); so != "" && strings.Contains(b.Text, so) {
					t.Errorf("%s: verdict sentence %q in a partial day", lang, b.Text)
				}
			}
			if b.Type == BlockText && b.Level == LevelFactors {
				t.Errorf("%s: comparison sentence in a partial day: %q", lang, b.Text)
			}
			if b.Type == BlockContributions {
				contributions++
			}
		}
		if contributions != 1 {
			t.Errorf("%s: the readiness effect stays as it is, got %d contribution blocks", lang, contributions)
		}
	}
}

func TestSleepScoreNamesWeakestPartOnlyWhenNotGood(t *testing.T) {
	texts := NewTexts(nil, "en")
	weak := texts.Get("sleepscore.weak_continuity")
	mixed := PresentSleepScore("d", &health.SleepQualityBreakdown{ScorePct: intp(52), DurationPct: 90, ContinuityPct: intp(60), StructurePct: intp(97), Confidence: "final"}, nil, "en")
	if !strings.Contains(mixed.Blocks[0].Text, weak) {
		t.Errorf("mixed night must name %q: %q", weak, mixed.Blocks[0].Text)
	}
	good := PresentSleepScore("d", &health.SleepQualityBreakdown{ScorePct: intp(85), DurationPct: 98, ContinuityPct: intp(92), StructurePct: intp(97), Confidence: "final"}, nil, "en")
	if strings.Contains(good.Blocks[0].Text, "weakest") || strings.Contains(good.Blocks[0].Text, weak) {
		t.Errorf("good night must not name a weak part: %q", good.Blocks[0].Text)
	}
}

func TestEnergySummaryLevelFollowsTheBankNotTheVerdict(t *testing.T) {
	mk := func(current int, verdict string) health.EnergyExplanation {
		return health.NewEnergyExplanation("2026-12-05", &health.EnergyBank{Capacity: 100, Current: current, DisplayBand: energyBandForTest(current), DrainSoFar: 100 - current, ActionVerdict: verdict,
			VerdictReason: "Your body is still recovering, so keep the effort low."}, nil, nil)
	}
	summary := func(e health.EnergyExplanation) ExplanationBlock { return PresentEnergy(e, nil, "en").Blocks[0] }
	texts := NewTexts(nil, "en")

	high := summary(mk(80, "active_recovery"))
	if strings.Contains(high.Text, texts.Get("presentation.so_what.energy.lower")) || !strings.HasPrefix(high.Text, texts.Get("summary.energy_good_but_easy")) {
		t.Errorf("high bank + recovery must not say energy is low: %q", high.Text)
	}
	if high.Action == "" || high.Tone != ToneWarning {
		t.Errorf("high bank + recovery keeps the verdict action: %+v", high)
	}
	if low := summary(mk(25, "active_recovery")); !strings.HasPrefix(low.Text, texts.Get("presentation.so_what.energy.lower")) {
		t.Errorf("low bank + recovery says energy is low: %q", low.Text)
	}
	if mod := summary(mk(80, "moderate")); strings.Contains(mod.Text, "low") || mod.Action != "" && mod.Tone == ToneWarning {
		t.Errorf("high bank + moderate stays calm: %+v", mod)
	}
}

// energyBandForTest is the energy_display_v1 band the storage layer attaches to a
// bank (cut points 70/40/20, see macros/energy_display_v1.sql). The presenter
// only reads EnergyBank.DisplayBand, so fixtures carry it explicitly.
func energyBandForTest(current int) string {
	switch {
	case current >= 70:
		return "good"
	case current >= 40:
		return "medium"
	case current >= 20:
		return "low"
	default:
		return "critical"
	}
}
