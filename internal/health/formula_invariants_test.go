package health

import (
	"math"
	"testing"
)

func TestReadinessBand_MonotonicBoundaries(t *testing.T) {
	cases := []struct {
		score int
		want  string
	}{
		{0, "low"},
		{49, "low"},
		{50, "fair"},
		{79, "fair"},
		{80, "optimal"},
		{100, "optimal"},
	}
	for _, c := range cases {
		if got := ReadinessBand(c.score); got != c.want {
			t.Fatalf("ReadinessBand(%d) = %q, want %q", c.score, got, c.want)
		}
	}
}

func TestScoreSleep_StatusFloorPreventsShortSleepGood(t *testing.T) {
	sri := 82.0
	sec := scoreSleep(RawMetrics{
		Sleep:                 []float64{5.8, 5.9, 5.7, 7.4, 7.5, 7.4, 7.5},
		Deep:                  []float64{1.5, 1.4, 1.4},
		Awake:                 []float64{0.1, 0.1, 0.1},
		SleepRegularityIndex:  &sri,
		SleepRegularityNights: 14,
	}, GetStrings("en"))
	if sec == nil {
		t.Fatalf("scoreSleep returned nil")
	}
	if sec.Status == "good" {
		t.Fatalf("short sleep status = %q, want not good", sec.Status)
	}
	if sec.Status != "fair" {
		t.Fatalf("short sleep status = %q, want fair", sec.Status)
	}
}

func TestComputeLegacyEnergyBank_MissingInputsReturnNil(t *testing.T) {
	ls := GetStrings("en")
	if got := computeLegacyEnergyBank(RawMetrics{}, 70, nil, ls); got != nil {
		t.Fatalf("computeLegacyEnergyBank without baseline data = %+v, want nil", got)
	}
	d := RawMetrics{
		HRV:   repeatFloat(40, minBaseline+2),
		Sleep: append([]float64{0}, repeatFloat(7.5, minBaseline+1)...),
	}
	if got := computeLegacyEnergyBank(d, 70, nil, ls); got != nil {
		t.Fatalf("computeLegacyEnergyBank with zero sleep today = %+v, want nil", got)
	}
	d.Sleep[0] = 7
	if got := computeLegacyEnergyBank(d, 70, nil, ls); got != nil {
		t.Fatal("missing resting heart rate should withhold legacy Energy")
	}

}

func TestComputeStrain_ClampsAndHandlesMissingBaselines(t *testing.T) {
	if got, _ := computeStrain(RawMetrics{}); got != 0 {
		t.Fatalf("computeStrain without baselines = %d, want 0", got)
	}
	got, _ := computeStrain(RawMetrics{
		StepsToday:             50000,
		StepsChronic28d:        5000,
		ActiveEnergyToday:      5000,
		ActiveEnergyChronic28d: 500,
	})
	if got != 100 {
		t.Fatalf("computeStrain high ratios = %d, want clamp to 100", got)
	}
}

func TestComputeAutonomicStress_Invariants(t *testing.T) {
	neutral := RawMetrics{
		HRV: repeatFloat(40, minBaseline+2),
		RHR: repeatFloat(55, minBaseline+2),
	}
	score, _, hrvZ := computeAutonomicStress(neutral)
	if score < 0 || score > 100 || math.IsNaN(hrvZ) || math.IsInf(hrvZ, 0) {
		t.Fatalf("neutral autonomic stress score=%d hrvZ=%v, want finite score in [0,100]", score, hrvZ)
	}

	loaded := RawMetrics{
		HRV: prependFloat(20, alternatingFloat(48, 52, minBaseline+1)),
		RHR: prependFloat(75, alternatingFloat(53, 57, minBaseline+1)),
	}
	score, _, hrvZ = computeAutonomicStress(loaded)
	if score <= 0 || score > 100 {
		t.Fatalf("loaded autonomic stress score=%d, want positive score in [1,100]", score)
	}
	if hrvZ >= 0 {
		t.Fatalf("loaded HRV z = %v, want negative", hrvZ)
	}
}

func TestChooseVerdictV2_PrecedenceBoundaries(t *testing.T) {
	bands := VerdictBands{Rest: 15, Recovery: 41, PushHard: 55}
	cases := []struct {
		name string
		hrvZ float64
		bank int
		want string
	}{
		{"hrv rest overrides high bank", hrvZRestBand, 100, "rest"},
		{"bank rest boundary", 0, bands.Rest, "rest"},
		{"hrv recovery boundary", hrvZLowerBand, 100, "active_recovery"},
		{"bank recovery boundary", 0, bands.Recovery, "active_recovery"},
		{"push requires both boundaries", hrvZUpperBand, bands.PushHard, "push_hard"},
		{"below push bank stays moderate", hrvZUpperBand, bands.PushHard - 1, "moderate"},
		{"below push hrv stays moderate", hrvZUpperBand - 0.01, bands.PushHard, "moderate"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ChooseVerdictV2(c.hrvZ, c.bank, bands); got != c.want {
				t.Fatalf("ChooseVerdictV2(%v, %d) = %q, want %q", c.hrvZ, c.bank, got, c.want)
			}
		})
	}
}

func TestComputeBriefing_StressHeadlineVetoesPushHard(t *testing.T) {
	d := RawMetrics{
		LastDate:               "2026-06-01",
		HRV:                    prependFloat(80, alternatingFloat(38, 42, minBaseline+1)),
		RHR:                    prependFloat(65, alternatingFloat(53, 57, minBaseline+1)),
		Resp:                   prependFloat(20, repeatFloat(14, minBaseline+1)),
		Sleep:                  prependFloat(6.0, alternatingFloat(7.4, 7.6, minBaseline+1)),
		StepsToday:             0,
		StepsChronic28d:        10000,
		ActiveEnergyToday:      0,
		ActiveEnergyChronic28d: 500,
	}
	// 65 is the readiness the former ComputeBriefing passed on for this input
	// (the stress headline caps it); the legacy bank takes it as morning capacity.
	headline := computeHeadline(d, GetStrings("en"))
	bank := computeLegacyEnergyBank(d, 65, headline, GetStrings("en"))
	if bank == nil {
		t.Fatalf("EnergyBank missing")
	}
	if headline == nil || headline.Key != "stress" {
		t.Fatalf("Headline = %+v, want stress", headline)
	}
	if bank.ActionVerdict == "push_hard" {
		t.Fatalf("stress headline must veto push_hard, got %+v", bank)
	}
	if chooseVerdict(bank.HRVZRaw, bank.Current) != "push_hard" {
		t.Fatalf("test setup: without the veto the verdict must be push_hard, got %+v", bank)
	}
}

func repeatFloat(v float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func prependFloat(v float64, rest []float64) []float64 {
	out := make([]float64, 0, len(rest)+1)
	out = append(out, v)
	out = append(out, rest...)
	return out
}

func alternatingFloat(a, b float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		if i%2 == 0 {
			out[i] = a
		} else {
			out[i] = b
		}
	}
	return out
}
