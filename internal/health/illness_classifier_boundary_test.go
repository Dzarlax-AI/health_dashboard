package health

import "testing"

// signalStrength is the strength of the metric signal the macros emit for the
// given evidence, or "" when none fires.
func signalStrength(t *testing.T, in IllnessEvidenceInput, metric string) string {
	t.Helper()
	for _, s := range computeIllnessMacro(t, in).Signals {
		if s.Metric == metric && s.Kind == "metric" {
			return s.Strength
		}
	}
	return ""
}

// Boundary behaviour of the physiological z-thresholds (characterization:
// pinned so the load thresholds cannot leak into them).
func TestIllnessMacroBoundaryZ(t *testing.T) {
	cases := []struct {
		z    float64
		want string
	}{{0.99, ""}, {1.0, "mild"}, {1.01, "mild"}, {1.49, "mild"}, {1.5, "strong"}, {1.51, "strong"}}
	for _, c := range cases {
		in := IllnessEvidenceInput{RHR: &MetricEvidenceInput{Metric: "resting_heart_rate", ZScore: c.z, Status: "ok"}}
		if got := signalStrength(t, in, "resting_heart_rate"); got != c.want {
			t.Errorf("z=%.2f strength=%q want %q", c.z, got, c.want)
		}
	}
	for _, c := range []struct {
		z    float64
		want string
	}{{-0.99, ""}, {-1.0, "mild"}, {-1.49, "mild"}, {-1.5, "strong"}, {-1.51, "strong"}} {
		in := IllnessEvidenceInput{HRV: &MetricEvidenceInput{Metric: "heart_rate_variability", ZScore: c.z, Status: "ok"}}
		if got := signalStrength(t, in, "heart_rate_variability"); got != c.want {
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
		in := IllnessEvidenceInput{SustainedHRLoad: &MetricEvidenceInput{Metric: "sustained_hr_load", Value: c.v, ZScore: 0, Status: "ok", ActivityContext: "normal"}}
		if got := signalStrength(t, in, "sustained_hr_load"); got != c.want {
			t.Errorf("load=%.2f strength=%q want %q", c.v, got, c.want)
		}
	}
	// A large ZScore with a small load must not fire.
	in := IllnessEvidenceInput{SustainedHRLoad: &MetricEvidenceInput{Metric: "sustained_hr_load", Value: 0.4, ZScore: 9, Status: "ok", ActivityContext: "normal"}}
	if got := signalStrength(t, in, "sustained_hr_load"); got != "" {
		t.Fatalf("load 0.4 with z=9 fired: %q", got)
	}
}

func TestProdromeBoundaryUsesLoadValue(t *testing.T) {
	mk := func(v float64) IllnessEvidenceInput {
		return IllnessEvidenceInput{
			SustainedHRLoad:      &MetricEvidenceInput{Metric: "sustained_hr_load", Value: v, ZScore: 0, Status: "ok", ActivityContext: "normal"},
			RHR:                  &MetricEvidenceInput{Metric: "resting_heart_rate", ZScore: 1.0, Status: "ok"},
			AutonomicPatternDays: 2,
		}
	}
	has := func(in IllnessEvidenceInput) bool {
		for _, s := range computeIllnessMacro(t, in).Signals {
			if s.Metric == "autonomic_prodrome" {
				return true
			}
		}
		return false
	}
	if has(mk(1.99)) {
		t.Fatalf("load 1.99 produced prodrome")
	}
	if !has(mk(2.0)) {
		t.Fatalf("load 2.0 did not produce prodrome")
	}
}

func TestStaleEvidenceNeverClassifiesAsNormal(t *testing.T) {
	for _, st := range []string{"stale", "warmup", "missing"} {
		in := IllnessEvidenceInput{
			RHR:             &MetricEvidenceInput{Metric: "resting_heart_rate", ZScore: 0, Status: st},
			SustainedHRLoad: &MetricEvidenceInput{Metric: "sustained_hr_load", Status: st},
		}
		for _, s := range computeIllnessMacro(t, in).Signals {
			if s.Status == "ok" {
				t.Errorf("status %q surfaced as ok: %+v", st, s)
			}
			if s.Contributes {
				t.Errorf("status %q contributes", st)
			}
		}
	}
}
