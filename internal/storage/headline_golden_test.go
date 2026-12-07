package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

// The headline_v1 macro against results pinned from the former Go headline
// evaluator. headline_cases.json.gz holds the ~110 hand-built fixtures and 600
// seeded random cases (every input and the en/ru headline) plus the four
// briefing scenarios; headline_health_cases.json holds the calendar-aligned
// fixtures of the former health-package headline tests. Both were generated
// once before the Go evaluator was deleted.
type headlineGoldenCase struct {
	Name     string
	Kind     string
	RHR      []float64
	HRV      []float64
	Sleep    []float64
	Awake    float64
	Legacy   bool
	Expected map[string]*health.HeadlineSignal
}

func (c headlineGoldenCase) fixture() headlineFixture {
	return headlineFixture{name: c.Name, rhr: c.RHR, hrv: c.HRV, sleep: c.Sleep, awake: c.Awake, legacy: c.Legacy}
}

type headlineGoldenFile struct {
	Cases []headlineGoldenCase
	Live  map[string]*health.HeadlineSignal
}

// sameHeadline compares what the macro decided (key, severity, metrics); the
// wording comes from the localisation files and is checked as non-empty so
// copy edits do not touch the fixtures.
func sameHeadline(got, want *health.HeadlineSignal) string {
	if (got == nil) != (want == nil) {
		return fmt.Sprintf("got %+v, golden %+v", got, want)
	}
	if got == nil {
		return ""
	}
	if got.Title == "" || got.Detail == "" {
		return fmt.Sprintf("empty wording: %+v", got)
	}
	g, w := *got, *want
	g.Title, g.Detail, w.Title, w.Detail = "", "", "", ""
	return goldenfix.Diff(g, w)
}

func TestHeadlineMacroMatchesGolden(t *testing.T) {
	var golden headlineGoldenFile
	goldenfix.Read(t, "headline_cases.json.gz", &golden)
	db := &DB{pool: macroParityPool(t)}
	ctx := context.Background()
	counts := map[string]int{}
	seen := map[string]int{}
	for _, c := range golden.Cases {
		counts[c.Kind]++
		d := c.fixture().raw()
		for _, lang := range []string{"en", "ru"} {
			got, err := db.headlineSQL(ctx, d, health.GetStrings(lang))
			if err != nil {
				t.Fatalf("%s: %v", c.Name, err)
			}
			if diff := sameHeadline(got, c.Expected[lang]); diff != "" {
				t.Fatalf("%s/%s: headline differs from golden: %s\n got    %+v\n golden %+v", c.Name, lang, diff, got, c.Expected[lang])
			}
			if got == nil {
				seen["nil"]++
			} else {
				seen[got.Key+"/"+got.Severity]++
			}
		}
	}
	if counts["fixture"] != 63 || counts["random"] != 600 {
		t.Fatalf("fixture holds %v cases", counts)
	}
	for _, want := range []string{"nil", "stress/warning", "sleep_debt/warning", "stable/info", "single_deviation/info",
		"single_deviation/warning", "single_deviation/positive"} {
		if seen[want] == 0 {
			t.Errorf("no case produced %s: %v", want, seen)
		}
	}
	t.Logf("outcomes: %v", seen)
}

type headlineHealthGoldenCase struct {
	Name     string
	Series   health.HeadlineSeries
	Expected map[string]*health.HeadlineSignal
	Bounds   *struct {
		Metric     string
		Meaningful bool
		Plausible  bool
	}
}

func TestHeadlineMacroMatchesGoldenHealthFixtures(t *testing.T) {
	var golden struct{ Cases []headlineHealthGoldenCase }
	goldenfix.Read(t, "headline_health_cases.json", &golden)
	pool := macroParityPool(t)
	ctx := context.Background()
	byName := map[string]map[string]*health.HeadlineSignal{}
	for _, c := range golden.Cases {
		v, err := headlineVerdictSQL(ctx, pool, c.Series)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		got := map[string]*health.HeadlineSignal{}
		for _, lang := range []string{"en", "ru", "sr"} {
			if v.Key != "" {
				got[lang] = health.HeadlineFromVerdict(v.Key, v.Severity, v.Deviation, v.Metrics, health.GetStrings(lang))
			}
			if diff := sameHeadline(got[lang], c.Expected[lang]); diff != "" {
				t.Fatalf("%s/%s: headline differs from golden: %s\n got    %+v\n golden %+v", c.Name, lang, diff, got[lang], c.Expected[lang])
			}
		}
		byName[c.Name] = got

		// The per-candidate bounds the macro applied (the former
		// headlineDeviationMeaningful / headlineDeviationPlausible table).
		if c.Bounds != nil {
			var steps struct {
				Deviation struct {
					Candidates []struct {
						Metric     string `json:"metric"`
						Plausible  bool   `json:"plausible"`
						Meaningful bool   `json:"meaningful"`
					} `json:"candidates"`
				} `json:"deviation"`
			}
			if err := json.Unmarshal(v.Steps, &steps); err != nil {
				t.Fatalf("%s: %v", c.Name, err)
			}
			found := false
			for _, cand := range steps.Deviation.Candidates {
				if cand.Metric != c.Bounds.Metric {
					continue
				}
				found = true
				if cand.Meaningful != c.Bounds.Meaningful || cand.Plausible != c.Bounds.Plausible {
					t.Errorf("%s: macro meaningful=%v plausible=%v, golden meaningful=%v plausible=%v",
						c.Name, cand.Meaningful, cand.Plausible, c.Bounds.Meaningful, c.Bounds.Plausible)
				}
			}
			if !found {
				t.Errorf("%s: macro explained no %s candidate: %s", c.Name, c.Bounds.Metric, v.Steps)
			}
		}
	}

	// Markers days old never stand in for today's: no stress or sleep-debt
	// headline, and no readiness cap from one.
	stale := byName["stale stress markers (3 days old)"]["en"]
	if stale != nil && (stale.Key == "stress" || stale.Key == "sleep_debt") {
		t.Fatalf("headline = %q on stale data", stale.Key)
	}
	b := health.RenderReadinessBriefing(health.RawMetrics{}, "en",
		&health.ReadinessProjection{RawScore: 70, DisplayScore: 70, Confidence: health.ReadinessConfidenceFinal}, nil, stale)
	if b.ReadinessCapReason == "stress_headline" || b.ReadinessCapReason == "sleep_debt_headline" {
		t.Fatalf("readiness capped by a stale headline: %q", b.ReadinessCapReason)
	}
	// The same markers on the LastDate night fire: RHR, sleep and awake.
	fresh := byName["stress on the LastDate night"]["en"]
	if fresh == nil || fresh.Key != "stress" || len(fresh.Metrics) != 3 {
		t.Fatalf("headline = %+v, want stress from RHR, sleep and awake", fresh)
	}
	// A 22% overnight drop is an artifact, not news; neither is a flat-baseline fall.
	if h := byName["implausible overnight RHR drop"]["en"]; h != nil {
		t.Fatalf("implausible RHR drop produced a headline: %+v", h)
	}
	for lang, h := range byName["flat baseline implausible drop"] {
		if h != nil && (h.Key == "stable" || h.Key == "single_deviation") {
			t.Fatalf("%s headline = %+v, want none for an implausible flat-baseline drop", lang, h)
		}
	}
	// One beat above usual is within the day-to-day wobble.
	if h := byName["ordinary noise"]["en"]; h == nil || h.Key != "stable" {
		t.Fatalf("headline = %+v, want stable", h)
	}
	// +7 bpm against a steady usual level is a real signal, worded without raw floats.
	for lang, h := range byName["plausible meaningful RHR change"] {
		if h == nil || h.Key != "single_deviation" || len(h.Metrics) != 1 || h.Metrics[0].Metric != "resting_heart_rate" {
			t.Fatalf("%s headline = %+v, want RHR deviation", lang, h)
		}
		if regexp.MustCompile(`\d[.,]\d`).MatchString(h.Detail) {
			t.Fatalf("%s detail shows a raw float: %q", lang, h.Detail)
		}
		if h.Severity == "warning" && !strings.HasSuffix(strings.TrimSpace(h.Detail), ".") {
			t.Fatalf("%s warning detail does not end with an action sentence: %q", lang, h.Detail)
		}
	}
}
