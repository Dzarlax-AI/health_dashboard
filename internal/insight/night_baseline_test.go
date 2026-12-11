package insight

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"health-receiver/internal/health"
)

// The insight_day/8 consistency fixture (insight_night_baseline_v7.json is the frozen /7 one, still
// replayed by test_insight_day.py). Each scenario is a night series of resting_hr and hrv, the
// night_baselines block the producer writes (NightBaselines over health.BuildNightBaseline) and, per key,
// readiness's z of the receipt day (ZToday mean_sd, the formula 5-7 estimator; nil when the baseline is not
// usable with freshness, as readiness formula 7 leaves the channel out) with the monitor state the
// receipt day's tile must get. test_insight_day.py builds /8 receipts from it, runs dbt and asserts the
// published tiles: the monitor's above/below/usual agrees with the direction of readiness's z for the
// same night. Regenerate with UPDATE_INSIGHT_NIGHT_FIXTURE=1 go test ./internal/insight/.
const nightFixturePath = "../../experiments/dbt_metrics/testdata/insight_night_baseline_v8.json"

// Monitor policy of the two keys (metric_presentation.yml insight_policy: z and min_delta); the Python
// side asserts the policy still has these values.
const (
	fixtureZ          = 1.5
	fixtureMinDeltaHR = 2.0
	fixtureMinDeltaMS = 4.0
)

var fixtureDay = time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)

type fixtureTile struct {
	State       string   `json:"state"`
	StateReason *string  `json:"state_reason"`
	Value       float64  `json:"value"`
	AsOf        string   `json:"as_of"`
	UsualLow    *float64 `json:"usual_low"`
	UsualHigh   *float64 `json:"usual_high"`
	ZToday      *float64 `json:"z_today"` // readiness z (mean_sd) of the receipt day; nil when not usable
}

type fixtureScenario struct {
	Name           string                              `json:"name"`
	Series         map[string][]Point                  `json:"series"`
	Provisional    []string                            `json:"provisional,omitempty"`
	NightBaselines map[string]map[string]NightBaseline `json:"night_baselines"`
	Expect         map[string]fixtureTile              `json:"expect"`
	HRVBelowFinds  *bool                               `json:"hrv_below_finding,omitempty"`
}

var fixtureWobble = []float64{0, 0.6, -0.6, 1, -1, 0.3, -0.3}

type nightSpec struct {
	base, amp float64
	over      map[int]float64 // offset -> value
	source    map[int]string  // offset -> source (default "watch")
	skip      func(off int) bool
	flat      bool
}

func (s nightSpec) observations(channel string) []health.NightObservation {
	var out []health.NightObservation
	for off := 44; off >= 0; off-- {
		if s.skip != nil && s.skip(off) {
			continue
		}
		v := s.base
		if !s.flat {
			v += fixtureWobble[off%7] * s.amp
		}
		if o, ok := s.over[off]; ok {
			v = o
		}
		v = Round3(v)
		src := "watch"
		if x, ok := s.source[off]; ok {
			src = x
		}
		method := ""
		if channel == health.NightChannelHRV {
			method = "sdnn"
		}
		out = append(out, health.NightObservation{Date: fixtureDay.AddDate(0, 0, -off).Format(time.DateOnly), Channel: channel,
			Value: v, Source: src, Epoch: "1", Method: method})
	}
	return out
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// expectTile is the test oracle of the /8 monitor rule for the receipt day's tile (age 0, shown).
func expectTile(key string, b health.NightBaseline, today health.NightObservation, provisional bool) fixtureTile {
	t := fixtureTile{Value: round1(today.Value), AsOf: today.Date}
	if b.Usability() == "" {
		t.ZToday = b.ZToday(health.NightEstimatorMeanSD)
	}
	reason := func(r string) *string { return &r }
	ln := key == "hrv"
	md := fixtureMinDeltaHR
	if ln {
		md = fixtureMinDeltaMS
	}
	var lo, hi, v, c, spread float64
	usable := b.Usability() == ""
	if usable {
		c, v = b.Mean, today.Value
		spread = math.Max(fixtureZ*b.SD, md)
		if ln {
			v = math.Log(today.Value)
			spread = math.Max(fixtureZ*b.SD, math.Log(1+md/math.Exp(c)))
			lo, hi = round1(math.Exp(c-spread)), round1(math.Exp(c+spread))
		} else {
			lo, hi = round1(c-spread), round1(c+spread)
		}
	}
	switch {
	case provisional:
		t.State, t.StateReason = "partial", reason("provisional_night")
	case !usable:
		t.State, t.StateReason = "insufficient", reason(b.Usability())
		return t
	case v > c+spread:
		t.State = "above"
	case v < c-spread:
		t.State = "below"
	default:
		t.State = "usual"
	}
	t.UsualLow, t.UsualHigh = &lo, &hi
	return t
}

func buildFixtureScenario(name string, hr, hrv nightSpec, provisional bool, hrvBelow *bool) fixtureScenario {
	obs := map[string][]health.NightObservation{health.NightChannelHR: hr.observations(health.NightChannelHR),
		health.NightChannelHRV: hrv.observations(health.NightChannelHRV)}
	sc := fixtureScenario{Name: name, Series: map[string][]Point{}, Expect: map[string]fixtureTile{}, HRVBelowFinds: hrvBelow}
	sc.NightBaselines = NightBaselines(fixtureDay, func(date, channel string) health.NightBaseline {
		return health.BuildNightBaseline(channel, date, obs[channel])
	})
	date := fixtureDay.Format(time.DateOnly)
	for key, channel := range NightBaselineKeys {
		for _, o := range obs[channel] {
			sc.Series[key] = append(sc.Series[key], Point{Date: o.Date, Value: o.Value})
		}
		today := obs[channel][len(obs[channel])-1]
		sc.Expect[key] = expectTile(key, health.BuildNightBaseline(channel, date, obs[channel]), today, provisional)
		if provisional {
			sc.Provisional = append(sc.Provisional, key)
		}
	}
	if len(sc.Provisional) == 2 {
		sc.Provisional = []string{"hrv", "resting_hr"}
	}
	return sc
}

// breakNights is a break of the nights D-20..D-1 (the watch was not worn).
func breakNights(off int) bool { return off >= 1 && off <= 20 }

func withSkip(s nightSpec, skip func(int) bool) nightSpec { s.skip = skip; return s }

func nightFixture() []fixtureScenario {
	hr := nightSpec{base: 55, amp: 1.5}
	hrv := nightSpec{base: 40, amp: 6}
	with := func(s nightSpec, over map[int]float64) nightSpec { s.over = over; return s }
	yes, no := true, false
	newSource := map[int]string{0: "ring"}
	return []fixtureScenario{
		buildFixtureScenario("usual_night", hr, hrv, false, nil),
		// a clearly low HRV night: the old 30-day median/MAD over linear ms read it as usual
		buildFixtureScenario("hrv_low_night", hr, with(hrv, map[int]float64{0: 26}), false, &no),
		buildFixtureScenario("hrv_two_low_nights", hr, with(hrv, map[int]float64{0: 26, 1: 25}), false, &yes),
		buildFixtureScenario("rhr_high_hrv_high", with(hr, map[int]float64{0: 63}), with(hrv, map[int]float64{0: 62}), false, nil),
		buildFixtureScenario("rhr_low", with(hr, map[int]float64{0: 49}), hrv, false, nil),
		// a flat baseline: the spread floor (1 bpm, ln(1.05)) and min_delta judge it, never "insufficient"
		buildFixtureScenario("flat_baseline_usual", nightSpec{base: 55, flat: true, over: map[int]float64{0: 56}},
			nightSpec{base: 40, flat: true, over: map[int]float64{0: 42}}, false, nil),
		buildFixtureScenario("flat_baseline_off", nightSpec{base: 55, flat: true, over: map[int]float64{0: 60}},
			nightSpec{base: 40, flat: true, over: map[int]float64{0: 50}}, false, nil),
		// tonight comes from another device: no baseline night of its cohort, the value is still shown
		buildFixtureScenario("cohort_warming", nightSpec{base: 55, amp: 1.5, source: newSource},
			nightSpec{base: 40, amp: 6, source: newSource}, false, nil),
		// the morning before the noon commitment: the tile is partial against tonight's baseline
		buildFixtureScenario("provisional_night", hr, with(hrv, map[int]float64{0: 26}), true, nil),
		// back after a three-week break (insight_day/8): nine baseline nights D-29..D-21, none in D-20..D-7.
		// The baseline is stale: the low values are shown with their date, no verdict, no finding.
		buildFixtureScenario("stale_after_break", withSkip(with(hr, map[int]float64{0: 63}), breakNights),
			withSkip(with(hrv, map[int]float64{0: 26, 1: 25}), breakNights), false, &no),
	}
}

func TestNightBaselineFixtureIsCurrent(t *testing.T) {
	got, err := json.MarshalIndent(nightFixture(), "", " ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if os.Getenv("UPDATE_INSIGHT_NIGHT_FIXTURE") == "1" {
		if err := os.WriteFile(filepath.Clean(nightFixturePath), got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(filepath.Clean(nightFixturePath))
	if err != nil {
		t.Fatalf("read fixture (regenerate with UPDATE_INSIGHT_NIGHT_FIXTURE=1): %v", err)
	}
	// Compared as JSON values with a relative tolerance, not byte for byte: the last bits of a
	// float differ between architectures (arm64 fuses multiply-add), and the fixture is generated
	// on one machine and checked on another.
	var gotV, wantV any
	if err := json.Unmarshal(got, &gotV); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &wantV); err != nil {
		t.Fatal(err)
	}
	if path, ok := fixtureEqual(gotV, wantV, "$"); !ok {
		t.Fatalf("%s is stale at %s: regenerate with UPDATE_INSIGHT_NIGHT_FIXTURE=1 go test ./internal/insight/", nightFixturePath, path)
	}
}

func fixtureEqual(a, b any, path string) (string, bool) {
	switch av := a.(type) {
	case float64:
		bv, ok := b.(float64)
		if !ok {
			return path, false
		}
		if av == bv || math.Abs(av-bv) <= 1e-9*math.Max(1, math.Max(math.Abs(av), math.Abs(bv))) {
			return "", true
		}
		return path, false
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return path, false
		}
		for k, x := range av {
			if p, ok := fixtureEqual(x, bv[k], path+"."+k); !ok {
				return p, false
			}
		}
		return "", true
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return path, false
		}
		for i := range av {
			if p, ok := fixtureEqual(av[i], bv[i], fmt.Sprintf("%s[%d]", path, i)); !ok {
				return p, false
			}
		}
		return "", true
	default:
		return path, a == b
	}
}

// The oracle agrees with readiness: an above/below state has the sign of readiness's z for the night.
func TestNightBaselineFixtureStatesFollowReadinessZ(t *testing.T) {
	seen := map[string]bool{}
	for _, sc := range nightFixture() {
		for key, tile := range sc.Expect {
			seen[tile.State] = true
			switch tile.State {
			case "above", "below":
				if tile.ZToday == nil || (tile.State == "above") != (*tile.ZToday > 0) {
					t.Fatalf("%s %s: state %s against readiness z %v", sc.Name, key, tile.State, tile.ZToday)
				}
			case "insufficient":
				if tile.ZToday != nil || tile.StateReason == nil ||
					(*tile.StateReason != health.NightBaselineCohortWarming && *tile.StateReason != health.NightBaselineStale) {
					t.Fatalf("%s %s: insufficient needs an unusable baseline: %+v", sc.Name, key, tile)
				}
			}
		}
	}
	for _, s := range []string{"above", "below", "usual", "insufficient", "partial"} {
		if !seen[s] {
			t.Fatalf("fixture has no %s tile", s)
		}
	}
}

func TestNightBaselinesCarryThreeDaysPerKey(t *testing.T) {
	sc := nightFixture()[0]
	for key := range NightBaselineKeys {
		days := sc.NightBaselines[key]
		if len(days) != NightBaselineDays {
			t.Fatalf("%s: %d days", key, len(days))
		}
		for age := 0; age < NightBaselineDays; age++ {
			b, ok := days[fixtureDay.AddDate(0, 0, -age).Format(time.DateOnly)]
			if !ok || b.Reason != "" || b.Center == nil || b.Spread == nil || b.N < 7 || b.Estimator != health.NightEstimatorMeanSD {
				t.Fatalf("%s age %d: %+v", key, age, b)
			}
		}
	}
	if s := sc.NightBaselines["hrv"][fixtureDay.Format(time.DateOnly)].Scale; s != health.NightScaleLn {
		t.Fatalf("hrv scale %q", s)
	}
	warming := NightBaselineFrom(health.NightBaseline{Scale: health.NightScaleLinear, N: 3, Reason: health.NightBaselineCohortWarming})
	if warming.Center != nil || warming.Spread != nil || warming.Reason != health.NightBaselineCohortWarming {
		t.Fatalf("warming baseline must carry no center: %+v", warming)
	}
	stale := NightBaselineFrom(health.NightBaseline{Scale: health.NightScaleLinear, N: 9, Fresh: 2, Mean: 55, SD: 1})
	if stale.Center != nil || stale.Spread != nil || stale.Reason != health.NightBaselineStale || stale.Fresh != 2 {
		t.Fatalf("stale baseline must carry no center: %+v", stale)
	}
}

// The stale scenario of the fixture: the receipt day's baseline of both keys is stale, and the tiles keep
// their value and date with no verdict.
func TestNightBaselineFixtureStaleAfterBreak(t *testing.T) {
	for _, sc := range nightFixture() {
		if sc.Name != "stale_after_break" {
			continue
		}
		for key := range NightBaselineKeys {
			b := sc.NightBaselines[key][fixtureDay.Format(time.DateOnly)]
			if b.Reason != health.NightBaselineStale || b.N < 7 || b.Fresh != 0 || b.Center != nil {
				t.Fatalf("%s: %+v", key, b)
			}
			tile := sc.Expect[key]
			if tile.State != "insufficient" || tile.ZToday != nil || tile.AsOf != fixtureDay.Format(time.DateOnly) {
				t.Fatalf("%s: %+v", key, tile)
			}
		}
		return
	}
	t.Fatal("no stale_after_break scenario")
}
