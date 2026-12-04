package health

import "testing"

func riskStatus(in *MetricEvidenceInput, spec metricEvalSpec) (string, bool) {
	evals := evalMetric(in, spec)
	if len(evals) == 0 {
		return "", false
	}
	return evals[0].signal.Strength, true
}

// Boundary behaviour of the physiological z-thresholds (characterization:
// unchanged by this fix, pinned so the load thresholds cannot leak into them).
func TestEvalMetricBoundaryZ(t *testing.T) {
	spec := metricEvalSpec{metric: "resting_heart_rate", role: "support", category: "autonomic", direction: "high", mildZ: 1.0, strongZ: 1.5, highIsBad: true}
	cases := []struct {
		z    float64
		want string
	}{{0.99, ""}, {1.0, "mild"}, {1.01, "mild"}, {1.49, "mild"}, {1.5, "strong"}, {1.51, "strong"}}
	for _, c := range cases {
		got, _ := riskStatus(&MetricEvidenceInput{Metric: "resting_heart_rate", ZScore: c.z, Status: "ok"}, spec)
		if got != c.want {
			t.Errorf("z=%.2f strength=%q want %q", c.z, got, c.want)
		}
	}
	lowSpec := metricEvalSpec{metric: "heart_rate_variability", role: "support", category: "autonomic", direction: "low", mildZ: -1.0, strongZ: -1.5}
	for _, c := range []struct {
		z    float64
		want string
	}{{-0.99, ""}, {-1.0, "mild"}, {-1.49, "mild"}, {-1.5, "strong"}, {-1.51, "strong"}} {
		got, _ := riskStatus(&MetricEvidenceInput{Metric: "heart_rate_variability", ZScore: c.z, Status: "ok"}, lowSpec)
		if got != c.want {
			t.Errorf("hrv z=%.2f strength=%q want %q", c.z, got, c.want)
		}
	}
}

// Load is judged on its own scale (Value, z-hours), never on ZScore.
func TestSustainedHRLoadBoundaryUsesOwnThresholds(t *testing.T) {
	for _, c := range []struct {
		v    float64
		want string
	}{{1.49, ""}, {1.5, "mild"}, {1.51, "mild"}, {1.99, "mild"}, {2.0, "strong"}, {2.01, "strong"}} {
		evals := evalSustainedHRLoad(&MetricEvidenceInput{Metric: "sustained_hr_load", Value: c.v, ZScore: 0, Status: "ok", ActivityContext: "normal"})
		got := ""
		if len(evals) > 0 {
			got = evals[0].signal.Strength
		}
		if got != c.want {
			t.Errorf("load=%.2f strength=%q want %q", c.v, got, c.want)
		}
	}
	// A large ZScore with a small load must not fire.
	if evals := evalSustainedHRLoad(&MetricEvidenceInput{Value: 0.4, ZScore: 9, Status: "ok", ActivityContext: "normal"}); len(evals) != 0 {
		t.Fatalf("load 0.4 with z=9 fired: %+v", evals)
	}
}

func TestProdromeBoundaryUsesLoadValue(t *testing.T) {
	mk := func(v float64) IllnessEvidenceInput {
		return IllnessEvidenceInput{
			SustainedHRLoad:      &MetricEvidenceInput{Value: v, ZScore: 0, Status: "ok", ActivityContext: "normal"},
			RHR:                  &MetricEvidenceInput{ZScore: 1.0, Status: "ok"},
			AutonomicPatternDays: 2,
		}
	}
	if got := evalAutonomicProdrome(mk(1.99)); len(got) != 0 {
		t.Fatalf("load 1.99 produced prodrome")
	}
	if got := evalAutonomicProdrome(mk(2.0)); len(got) != 1 {
		t.Fatalf("load 2.0 did not produce prodrome")
	}
}

func TestStaleEvidenceNeverClassifiesAsNormal(t *testing.T) {
	for _, st := range []string{"stale", "warmup", "missing"} {
		in := IllnessEvidenceInput{
			RHR:             &MetricEvidenceInput{ZScore: 0, Status: st},
			SustainedHRLoad: &MetricEvidenceInput{Status: st},
		}
		for _, e := range evaluateIllnessSignals(in) {
			if e.signal.Status == "ok" {
				t.Errorf("status %q surfaced as ok: %+v", st, e.signal)
			}
			if e.contributes {
				t.Errorf("status %q contributes", st)
			}
		}
	}
}
