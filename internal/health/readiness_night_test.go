package health

import (
	"encoding/json"
	"reflect"
	"testing"
)

func nightFixtureMetrics(hrvN int) RawMetrics {
	hrv, hr := 52.0, 51.0
	nights := func(device string, value float64, n int, dates ...string) []NightValue {
		var out []NightValue
		for i, d := range dates {
			v := NightValue{Date: d, Value: value, N: 90, CoverageH: 7, Device: device, Epoch: "e", Method: "m"}
			if i == 0 {
				v.N = n
			}
			out = append(out, v)
		}
		return out
	}
	evidence := &ReadinessEvidenceInput{Date: "2026-12-09",
		HRV: ReadinessComponentEvidence{Metric: "heart_rate_variability", Value: &hrv, Present: true, EvaluatedDate: "2026-12-09", SourceDate: "2026-12-09",
			Freshness: ReadinessFreshnessOK, Confidence: ReadinessConfidenceProvisional, SampleCount: hrvN},
		RHR: ReadinessComponentEvidence{Metric: "resting_heart_rate", Value: &hr, Present: true, EvaluatedDate: "2026-12-09", SourceDate: "2026-12-09",
			Freshness: ReadinessFreshnessOK, Confidence: ReadinessConfidenceFinal, SampleCount: 90}}
	return RawMetrics{LastDate: "2026-12-09", NightWindow: true, ReadinessEvidence: evidence, NightHRVQuality: "limited",
		// HRV: tonight plus 3 baseline nights (warming); heart rate: tonight plus 7 baseline nights.
		NightHRV:       nights("Apple Watch", 52, hrvN, "2026-12-09", "2026-12-01", "2026-11-30", "2026-11-25"),
		NightHR:        nights("Apple Watch", 51, 90, "2026-12-09", "2026-12-02", "2026-12-01", "2026-11-30", "2026-11-29", "2026-11-28", "2026-11-27", "2026-11-26"),
		LatestNightHRV: &LatestNight{Value: 52, Date: "2026-12-09", N: hrvN, Source: "Apple Watch"},
	}
}

// Three HRV samples are a normal night value: the briefing neither marks the day as data still arriving
// nor attaches a provisional confidence to the component, while the machine quality stays "limited".
func TestNightBriefingNeverTreatsThreeHRVSamplesAsThin(t *testing.T) {
	for _, n := range []int{3, 4, 12} {
		d := nightFixtureMetrics(n)
		MarkNightEvidence(&d)
		p := &ReadinessProjection{Status: "calculated", RawScore: 80, DisplayScore: 80, Confidence: ReadinessConfidenceFinal,
			PresentWeight: 1, ComponentsPresent: []string{"hrv", "rhr", "sleep"}}
		resp := readinessBriefingWithQuality(d, GetStrings("en"), p, nil, nil)
		if resp.ReadinessServing.Status != ReadinessServingFresh {
			t.Errorf("n=%d: serving %q, want fresh", n, resp.ReadinessServing.Status)
		}
		var hrvComponent *ReadinessComponentSummary
		for i := range resp.ReadinessComponents {
			if resp.ReadinessComponents[i].Metric == "heart_rate_variability" {
				hrvComponent = &resp.ReadinessComponents[i]
			}
		}
		if hrvComponent == nil || hrvComponent.Confidence != ReadinessConfidenceFinal || hrvComponent.Window != "night" ||
			hrvComponent.NightDate != "2026-12-09" || hrvComponent.SampleCount != n || hrvComponent.Device != "Apple Watch" ||
			hrvComponent.CoverageH == nil || *hrvComponent.CoverageH != 7 || hrvComponent.Quality != "limited" {
			t.Errorf("n=%d: hrv component %+v", n, hrvComponent)
		}
		if resp.ReadinessComponentsBasis != "full" || *resp.ReadinessComponentsUsed != 3 || *resp.ReadinessComponentsTotal != 3 {
			t.Errorf("n=%d: basis %q", n, resp.ReadinessComponentsBasis)
		}
		if got := resp.ReadinessBaselineWarming; !reflect.DeepEqual(got, []string{"hrv"}) {
			t.Errorf("n=%d: baseline warming %v, want [hrv] (3 baseline nights of 7)", n, got)
		}
	}
}

func TestNightBriefingPartialBasisAndLatestNightOnlyWhenKnown(t *testing.T) {
	d := nightFixtureMetrics(5)
	d.NightHRV = d.NightHRV[1:] // no HRV night for the date
	d.LatestNightHRV = &LatestNight{Value: 49, Date: "2026-12-01", N: 4, Source: "Apple Watch"}
	d.LatestNightHR = nil // no heart-rate night ever qualified
	MarkNightEvidence(&d)
	p := &ReadinessProjection{Status: "calculated", RawScore: 78, DisplayScore: 78, Confidence: ReadinessConfidenceFinal,
		PresentWeight: 0.6, ComponentsPresent: []string{"rhr", "sleep"}}
	resp := readinessBriefingWithQuality(d, GetStrings("en"), p, nil, nil)
	if resp.ReadinessComponentsBasis != "partial" || *resp.ReadinessComponentsUsed != 2 || *resp.ReadinessComponentsTotal != 3 {
		t.Fatalf("basis %q used %v", resp.ReadinessComponentsBasis, resp.ReadinessComponentsUsed)
	}
	if resp.LatestNightHRV == nil || resp.LatestNightHRV.NightDate != "2026-12-01" || resp.LatestNightHRV.Value != 49 || resp.LatestNightHRV.N != 4 {
		t.Fatalf("latest HRV night %+v", resp.LatestNightHRV)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if _, present := wire["latest_night_hr"]; present {
		t.Fatal("latest_night_hr must be omitted when no night qualified, never a 0 or an average")
	}
	if wire["readiness_components_basis"] != "partial" {
		t.Fatalf("wire basis %v", wire["readiness_components_basis"])
	}
}

func TestDayBriefingCarriesNoNightFields(t *testing.T) {
	d := nightFixtureMetrics(5)
	d.NightWindow = false
	p := &ReadinessProjection{Status: "calculated", RawScore: 78, DisplayScore: 78, Confidence: ReadinessConfidenceFinal,
		PresentWeight: 1, ComponentsPresent: []string{"hrv", "rhr", "sleep"}}
	resp := readinessBriefingWithQuality(d, GetStrings("en"), p, nil, nil)
	raw, _ := json.Marshal(resp)
	var wire map[string]any
	_ = json.Unmarshal(raw, &wire)
	for _, key := range []string{"latest_night_hr", "latest_night_hrv", "readiness_components_basis", "readiness_components_used",
		"readiness_components_total", "readiness_baseline_warming"} {
		if _, present := wire[key]; present {
			t.Errorf("%s present on a day-series briefing", key)
		}
	}
	for _, c := range resp.ReadinessComponents {
		if c.Window != "" || c.NightDate != "" || c.Device != "" || c.Quality != "" || c.CoverageH != nil {
			t.Errorf("day component carries night facts: %+v", c)
		}
	}
}

// The new fields are optional on the wire: a response written before they existed decodes, and one with them round-trips.
func TestBriefingDecodesWithAndWithoutNightFields(t *testing.T) {
	without := `{"date":"2026-12-09","readiness_score":71,"readiness_components":[{"metric":"heart_rate_variability","present":true,"freshness":"ok","sample_count":5}]}`
	var old BriefingResponse
	if err := json.Unmarshal([]byte(without), &old); err != nil {
		t.Fatal(err)
	}
	if old.LatestNightHR != nil || old.ReadinessComponentsBasis != "" || old.ReadinessComponents[0].Window != "" {
		t.Fatalf("old response decoded with night fields: %+v", old)
	}
	with := `{"date":"2026-12-09","readiness_score":71,"readiness_components_used":2,"readiness_components_total":3,"readiness_components_basis":"partial",` +
		`"readiness_baseline_warming":["hrv"],"latest_night_hr":{"value":51,"night_date":"2026-12-09","n":90,"source":"Apple Watch"},` +
		`"readiness_components":[{"metric":"heart_rate_variability","present":true,"freshness":"ok","sample_count":3,"window":"night","night_date":"2026-12-09","coverage_h":4.5,"device":"Apple Watch","quality":"limited"}]}`
	var next BriefingResponse
	if err := json.Unmarshal([]byte(with), &next); err != nil {
		t.Fatal(err)
	}
	if next.LatestNightHR == nil || next.LatestNightHR.Source != "Apple Watch" || *next.ReadinessComponentsUsed != 2 ||
		next.ReadinessComponents[0].Quality != "limited" || *next.ReadinessComponents[0].CoverageH != 4.5 {
		t.Fatalf("new response: %+v", next)
	}
	again, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	var a, b map[string]any
	_ = json.Unmarshal([]byte(with), &a)
	_ = json.Unmarshal(again, &b)
	for _, key := range []string{"readiness_components_used", "readiness_components_basis", "readiness_baseline_warming", "latest_night_hr"} {
		if !reflect.DeepEqual(a[key], b[key]) {
			t.Errorf("%s: %v != %v", key, a[key], b[key])
		}
	}
}
