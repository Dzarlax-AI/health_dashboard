package storage

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

var updateHeadlineV2 = flag.Bool("update-headline-v2", false, "rewrite fixtures/golden/headline_v2_cases.json from the macro")

// headline_v2 (the headline of readiness formula 5) on night series. Every case builds the receipt inputs of
// the headline (NightHR, NightHRV, calendar-aligned sleep, awake) for the date headlineV2Date. The wanted key
// and the signals that fired are written next to the case; the full verdict is pinned in
// fixtures/golden/headline_v2_cases.json (regenerate with -update-headline-v2 and review the diff).

const headlineV2Date = "2026-11-02"

var (
	watchCohort = health.NightValue{Device: "Apple Watch", Epoch: "e2", Method: "median", N: 40, CoverageH: 7, PointsVersion: "x"}
	ouraCohort  = health.NightValue{Device: "Oura", Epoch: "e2", Method: "median", N: 40, CoverageH: 7, PointsVersion: "x"}
)

func daysBack(n int) string {
	d, _ := time.Parse(time.DateOnly, headlineV2Date)
	return d.AddDate(0, 0, -n).Format(time.DateOnly)
}

// nightsAt builds the nights of one cohort: back -> value (back 0 = the night of D, negative = after D).
// The result is newest first.
func nightsAt(c health.NightValue, vals map[int]float64) []health.NightValue {
	out := []health.NightValue{}
	for back := -3; back <= 40; back++ {
		if v, ok := vals[back]; ok {
			n := c
			n.Date, n.Value = daysBack(back), v
			out = append(out, n)
		}
	}
	// newest first
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// altNights fills back = from..to (inclusive) with a, b, a, b ...
func altNights(a, b float64, from, to int) map[int]float64 {
	m := map[int]float64{}
	for back := from; back <= to; back++ {
		if (back-from)%2 == 0 {
			m[back] = a
		} else {
			m[back] = b
		}
	}
	return m
}

func with(m map[int]float64, kv ...float64) map[int]float64 {
	out := map[int]float64{}
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[int(kv[i])] = kv[i+1]
	}
	return out
}

// sleepSeries is the 30-day calendar-aligned sleep series (7 / 8 alternating, mean 7.5, SD 0.5) with today
// replaced; today < 0 leaves D without data.
func sleepSeries(today float64) []*float64 {
	out := make([]*float64, 30)
	for i := range out {
		v := 7.0
		if i%2 == 1 {
			v = 8
		}
		out[i] = &v
	}
	if today < 0 {
		out[0] = nil
	} else {
		out[0] = &today
	}
	return out
}

func awakeOf(v float64) *float64 { return &v }

type headlineV2Case struct {
	name    string
	hr, hrv []health.NightValue
	sleep   []*float64
	awake   *float64
	want    string   // headline key, "" = no headline
	signals []string // metrics of the headline, in order
}

func headlineV2Cases() []headlineV2Case {
	hrBase := altNights(54, 56, 7, 20)        // 14 baseline nights, mean 55, SD 1
	hrvBase := altNights(40, 44, 7, 20)       // mean 42, SD 2
	hrSix := altNights(54, 56, 7, 12)         // 6 baseline nights
	hrvSix := altNights(40, 44, 7, 12)        // 6 baseline nights
	hrSeven := altNights(54, 56, 7, 13)       // 7 baseline nights
	hrvSeven := altNights(40, 44, 7, 13)      // 7 baseline nights
	recent := func(hr bool) map[int]float64 { // nights D-1..D-6 around the usual level
		if hr {
			return altNights(55, 55, 1, 6)
		}
		return altNights(42, 42, 1, 6)
	}
	hrAll := func(today float64) map[int]float64 { return with(hrBase, 0, today) }
	hrvAll := func(today float64) map[int]float64 { return with(hrvBase, 0, today) }
	for k, v := range recent(true) {
		hrBase[k] = v
	}
	for k, v := range recent(false) {
		hrvBase[k] = v
	}
	// hr / hrv with a calm last week plus the baseline
	w := func(m map[int]float64) []health.NightValue { return nightsAt(watchCohort, m) }
	return []headlineV2Case{
		{name: "calm", hr: w(hrAll(55)), hrv: w(hrvAll(42)), sleep: sleepSeries(7.5), want: "stable"},
		{name: "stress_hr_up_and_hrv_down", hr: w(hrAll(62)), hrv: w(hrvAll(38)), sleep: sleepSeries(7.5), want: "stress",
			signals: []string{"night_heart_rate", "heart_rate_variability"}},
		{name: "single_night_hr_deviation", hr: w(hrAll(62)), hrv: w(hrvAll(42)), sleep: sleepSeries(7.5), want: "single_deviation",
			signals: []string{"night_heart_rate"}},
		{name: "single_hrv_deviation", hr: w(hrAll(55)), hrv: w(hrvAll(36)), sleep: sleepSeries(7.5), want: "single_deviation",
			signals: []string{"heart_rate_variability"}},
		{name: "hr_up_with_short_sleep_is_stress", hr: w(hrAll(62)), hrv: w(hrvAll(42)), sleep: sleepSeries(6.0), want: "stress",
			signals: []string{"night_heart_rate", "sleep_total"}},
		{name: "sleep_debt_without_any_night", sleep: sleepSeries(5.8), want: "sleep_debt", signals: []string{"sleep_total"}},
		{name: "short_sleep_and_awake_is_stress_without_nights", sleep: sleepSeries(6.0), awake: awakeOf(0.8), want: "stress",
			signals: []string{"sleep_total", "sleep_awake"}},
		// 6 baseline nights are not a baseline: no trigger however large the deviation; 7 are.
		{name: "six_baseline_nights_no_trigger", hr: w(with(hrSix, 0, 70)), hrv: w(with(hrvSix, 0, 20)), sleep: nil, want: ""},
		{name: "six_baseline_nights_sleep_ok_only_stable", hr: w(with(hrSix, 0, 70)), hrv: w(with(hrvSix, 0, 20)), sleep: sleepSeries(7.5), want: "stable"},
		{name: "seven_baseline_nights_trigger", hr: w(with(hrSeven, 0, 66)), hrv: w(with(hrvSeven, 0, 36)), sleep: nil, want: "stress",
			signals: []string{"night_heart_rate", "heart_rate_variability"}},
		// the night of D is missing: nothing fires, however high the other nights are
		{name: "night_of_D_missing", hr: w(with(hrBase, 1, 80)), hrv: w(with(hrvBase, 1, 10)), sleep: nil, want: ""},
		{name: "night_of_D_missing_sleep_ok_is_stable", hr: w(hrBase), hrv: w(hrvBase), sleep: sleepSeries(7.5), want: "stable"},
		{name: "no_nights_no_sleep", want: ""},
		// cohort: a night of another device never enters the baseline
		{name: "cohort_change_resets_baseline",
			hr:    append(w(altNights(60, 60, 0, 3)), nightsAt(ouraCohort, altNights(54, 56, 7, 20))...),
			hrv:   append(w(altNights(30, 30, 0, 3)), nightsAt(ouraCohort, altNights(40, 44, 7, 20))...),
			sleep: nil, want: ""},
		{name: "other_cohort_nights_do_not_change_the_baseline",
			hr:    append(w(with(hrSeven, 0, 66)), nightsAt(ouraCohort, altNights(20, 20, 14, 28))...),
			hrv:   append(w(with(hrvSeven, 0, 36)), nightsAt(ouraCohort, altNights(90, 90, 14, 28))...),
			sleep: nil, want: "stress", signals: []string{"night_heart_rate", "heart_rate_variability"}},
		// as-of: a night dated after D never counts
		{name: "night_after_D_ignored", hr: w(with(hrAll(55), -1, 100)), hrv: w(with(hrvAll(42), -1, 5)), sleep: sleepSeries(7.5), want: "stable"},
		// no sleep today and an HR deviation: a deviation, never stress or sleep_debt
		{name: "sleep_missing_never_debt", hr: w(hrAll(62)), hrv: w(hrvAll(42)), sleep: sleepSeries(-1), want: "single_deviation",
			signals: []string{"night_heart_rate"}},
		{name: "hrv_low_alone_is_below_baseline", hr: w(hrAll(55)), hrv: w(hrvAll(37)), sleep: sleepSeries(7.5), want: "single_deviation",
			signals: []string{"heart_rate_variability"}},
	}
}

type headlineV2Golden struct {
	Name    string
	Input   health.HeadlineNightSeries
	Verdict struct {
		Key, Severity, Deviation string
		Metrics                  []health.HeadlineMetricDelta
	}
}

func runHeadlineV2(t *testing.T, c headlineV2Case) headlineVerdict {
	t.Helper()
	db := &DB{pool: macroParityPool(t)}
	in := health.HeadlineNightSeries{Date: headlineV2Date, NightHR: c.hr, NightHRV: c.hrv, Sleep: c.sleep, Awake: c.awake}
	if in.NightHR == nil {
		in.NightHR = []health.NightValue{}
	}
	if in.NightHRV == nil {
		in.NightHRV = []health.NightValue{}
	}
	v, err := headlineNightVerdictWith(context.Background(), db.pool, headlineNightV2Query, in)
	if err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	return v
}

func TestHeadlineV2Decisions(t *testing.T) {
	for _, c := range headlineV2Cases() {
		t.Run(c.name, func(t *testing.T) {
			v := runHeadlineV2(t, c)
			if v.Key != c.want {
				t.Fatalf("headline key %q, want %q\nsteps %s", v.Key, c.want, v.Steps)
			}
			if c.want == "" || c.want == "stable" {
				return
			}
			var got []string
			for _, m := range v.Metrics {
				got = append(got, m.Metric)
			}
			if len(got) != len(c.signals) {
				t.Fatalf("metrics %v, want %v", got, c.signals)
			}
			for i := range got {
				if got[i] != c.signals[i] {
					t.Fatalf("metrics %v, want %v", got, c.signals)
				}
			}
		})
	}
}

// The headline of a night that cannot be compared (no night, short baseline, other cohort) is never an alarm.
func TestHeadlineV2MissingNightsNeverAlarm(t *testing.T) {
	for _, c := range headlineV2Cases() {
		switch c.name {
		case "six_baseline_nights_no_trigger", "six_baseline_nights_sleep_ok_only_stable", "night_of_D_missing",
			"night_of_D_missing_sleep_ok_is_stable", "no_nights_no_sleep", "cohort_change_resets_baseline":
			v := runHeadlineV2(t, c)
			if v.Key == "stress" || v.Key == "sleep_debt" || v.Key == "single_deviation" {
				t.Errorf("%s: %s fired without a comparable night", c.name, v.Key)
			}
		}
	}
}

// The baseline of the night channels is the cohort of the night of D only.
func TestHeadlineV2BaselineIsOwnCohort(t *testing.T) {
	var own, mixed headlineV2Case
	for _, c := range headlineV2Cases() {
		switch c.name {
		case "seven_baseline_nights_trigger":
			own = c
		case "other_cohort_nights_do_not_change_the_baseline":
			mixed = c
		}
	}
	a, b := runHeadlineV2(t, own), runHeadlineV2(t, mixed)
	if len(a.Metrics) != 2 || len(b.Metrics) != 2 {
		t.Fatalf("metrics %v / %v", a.Metrics, b.Metrics)
	}
	for i := range a.Metrics {
		if diff := goldenfix.Diff(a.Metrics[i], b.Metrics[i]); diff != "" {
			t.Errorf("baseline moved by a night of another cohort: %s", diff)
		}
	}
	// seven nights of 54, 56, 54, 56, 54, 56, 54
	if !closeEnough(a.Metrics[0].Baseline, 384.0/7) || !closeEnough(b.Metrics[0].Baseline, 384.0/7) {
		t.Errorf("night heart rate baseline %v / %v, want %v", a.Metrics[0].Baseline, b.Metrics[0].Baseline, 384.0/7)
	}
}

// The wording follows the new signal label with the resting heart rate text until U5 supplies copy.
func TestHeadlineV2WordingRendersNightHeartRate(t *testing.T) {
	for _, c := range headlineV2Cases() {
		if c.name != "stress_hr_up_and_hrv_down" && c.name != "single_night_hr_deviation" {
			continue
		}
		v := runHeadlineV2(t, c)
		for _, lang := range []string{"en", "ru", "sr"} {
			h := health.HeadlineFromVerdict(v.Key, v.Severity, v.Deviation, v.Metrics, health.GetStrings(lang))
			if h == nil || h.Title == "" || h.Detail == "" {
				t.Fatalf("%s/%s: empty headline %+v", c.name, lang, h)
			}
			if c.want == "single_deviation" && h.Title == health.GetStrings(lang)["headline_dev_generic"] {
				t.Errorf("%s/%s: generic title for night_heart_rate", c.name, lang)
			}
		}
	}
}

func TestHeadlineV2MatchesGolden(t *testing.T) {
	path := filepath.Join(goldenfix.Dir(), "headline_v2_cases.json")
	if *updateHeadlineV2 {
		var out []headlineV2Golden
		for _, c := range headlineV2Cases() {
			v := runHeadlineV2(t, c)
			g := headlineV2Golden{Name: c.name, Input: health.HeadlineNightSeries{Date: headlineV2Date, NightHR: c.hr, NightHRV: c.hrv, Sleep: c.sleep, Awake: c.awake}}
			g.Verdict.Key, g.Verdict.Severity, g.Verdict.Deviation, g.Verdict.Metrics = v.Key, v.Severity, v.Deviation, v.Metrics
			out = append(out, g)
		}
		raw := []byte("[\n")
		for i, g := range out {
			line, err := json.Marshal(g)
			if err != nil {
				t.Fatal(err)
			}
			raw = append(raw, line...)
			if i < len(out)-1 {
				raw = append(raw, ',')
			}
			raw = append(raw, '\n')
		}
		raw = append(raw, "]\n"...)
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var golden []headlineV2Golden
	goldenfix.Read(t, "headline_v2_cases.json", &golden)
	if len(golden) != len(headlineV2Cases()) {
		t.Fatalf("golden holds %d cases, test builds %d (run with -update-headline-v2)", len(golden), len(headlineV2Cases()))
	}
	db := &DB{pool: macroParityPool(t)}
	for _, g := range golden {
		in := g.Input
		if in.NightHR == nil {
			in.NightHR = []health.NightValue{}
		}
		if in.NightHRV == nil {
			in.NightHRV = []health.NightValue{}
		}
		v, err := headlineNightVerdictWith(context.Background(), db.pool, headlineNightV2Query, in)
		if err != nil {
			t.Fatalf("%s: %v", g.Name, err)
		}
		got := g
		got.Verdict.Key, got.Verdict.Severity, got.Verdict.Deviation, got.Verdict.Metrics = v.Key, v.Severity, v.Deviation, v.Metrics
		if diff := goldenfix.Diff(got.Verdict, g.Verdict); diff != "" {
			t.Errorf("%s: verdict differs from golden: %s\n got    %+v\n golden %+v", g.Name, diff, got.Verdict, g.Verdict)
		}
	}
}
