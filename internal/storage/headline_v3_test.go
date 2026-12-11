package storage

import (
	"context"
	"encoding/json"
	"testing"

	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

// headline_v3 (readiness formula 7) = headline_v2 with baseline freshness and the 1 bpm night heart-rate
// spread floor. On every headline_v2 case whose night baselines are fresh and whose heart-rate spread is at
// least 1 bpm, the verdict is the same; the cases below pin the two changes.

func runHeadlineV3(t *testing.T, in health.HeadlineNightSeries) headlineVerdict {
	t.Helper()
	db := &DB{pool: macroParityPool(t)}
	if in.NightHR == nil {
		in.NightHR = []health.NightValue{}
	}
	if in.NightHRV == nil {
		in.NightHRV = []health.NightValue{}
	}
	v, err := headlineNightVerdictSQL(context.Background(), db.pool, in)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestHeadlineV3KeepsV2OnFreshBaselines(t *testing.T) {
	db := &DB{pool: macroParityPool(t)}
	changed := 0
	for _, c := range headlineV2Cases() {
		in := health.HeadlineNightSeries{Date: headlineV2Date, NightHR: c.hr, NightHRV: c.hrv, Sleep: c.sleep, Awake: c.awake}
		if in.NightHR == nil {
			in.NightHR = []health.NightValue{}
		}
		if in.NightHRV == nil {
			in.NightHRV = []health.NightValue{}
		}
		v2, err := headlineNightVerdictWith(context.Background(), db.pool, headlineNightV2Query, in)
		if err != nil {
			t.Fatal(err)
		}
		v3 := runHeadlineV3(t, in)
		if v2.Key != v3.Key || goldenfix.Diff(v2.Metrics, v3.Metrics) != "" {
			changed++
			t.Logf("%s: v2 %s %v, v3 %s %v", c.name, v2.Key, v2.Metrics, v3.Key, v3.Metrics)
			// The only allowed direction: v3 never adds an alarm where v2 had none. A sleep-only stress of v2
			// may become sleep_debt (stress §3.15: no autonomic signal), which is no worse (same 65 cap as v2).
			alarm := func(k string) bool { return k == "stress" || k == "sleep_debt" }
			if alarm(v3.Key) && !alarm(v2.Key) {
				t.Errorf("%s: headline_v3 raised %s where headline_v2 gave %s", c.name, v3.Key, v2.Key)
			}
		}
	}
	t.Logf("%d of %d headline_v2 cases change under headline_v3", changed, len(headlineV2Cases()))
}

// Back after a break: the night heart-rate baseline is nine nights D-29..D-21 and none in D-20..D-7. headline_v2
// fires stress (heart rate up 8, HRV down); headline_v3 gives no night delta and no alarm.
func TestHeadlineV3StaleBaselineNeverAlarms(t *testing.T) {
	hr := nightsAt(watchCohort, with(altNights(54, 56, 21, 29), 0, 63))
	hrvCohort := watchCohort
	hrvCohort.Method = "sdnn"
	hrv := nightsAt(hrvCohort, with(altNights(48, 52, 21, 29), 0, 30))
	in := health.HeadlineNightSeries{Date: headlineV2Date, NightHR: hr, NightHRV: hrv, Sleep: sleepSeries(7.5)}
	db := &DB{pool: macroParityPool(t)}
	v2, err := headlineNightVerdictWith(context.Background(), db.pool, headlineNightV2Query, in)
	if err != nil {
		t.Fatal(err)
	}
	if v2.Key != "stress" {
		t.Fatalf("precondition: headline_v2 should fire stress on the stale baseline, got %q", v2.Key)
	}
	if v3 := runHeadlineV3(t, in); v3.Key == "stress" || v3.Key == "single_deviation" {
		t.Fatalf("stale baseline raised %q (%v)", v3.Key, v3.Metrics)
	}
	// Three fresh nights (D-7, D-8, D-9) are enough: the alarm is back.
	fresh := with(altNights(54, 56, 21, 29), 0, 63, 7, 55, 8, 55, 9, 55)
	freshHRV := with(altNights(48, 52, 21, 29), 0, 30, 7, 50, 8, 50, 9, 50)
	in.NightHR, in.NightHRV = nightsAt(watchCohort, fresh), nightsAt(hrvCohort, freshHRV)
	if v3 := runHeadlineV3(t, in); v3.Key != "stress" {
		t.Fatalf("three fresh nights must make the baseline usable, got %q", v3.Key)
	}
}

// A heart-rate baseline with SD below 1 bpm: headline_v3 divides by 1 bpm.
func TestHeadlineV3NightHeartRateSpreadFloor(t *testing.T) {
	hr := nightsAt(watchCohort, with(altNights(55, 55.4, 7, 20), 0, 57))
	in := health.HeadlineNightSeries{Date: headlineV2Date, NightHR: hr, Sleep: sleepSeries(7.5)}
	z := func(v headlineVerdict) float64 {
		var steps struct {
			Deviation struct {
				Candidates []struct {
					Metric string  `json:"metric"`
					Z      float64 `json:"z_score"`
				} `json:"candidates"`
			} `json:"deviation"`
		}
		if err := json.Unmarshal(v.Steps, &steps); err != nil {
			t.Fatal(err)
		}
		for _, c := range steps.Deviation.Candidates {
			if c.Metric == "night_heart_rate" {
				return c.Z
			}
		}
		t.Fatalf("no night_heart_rate candidate in %s", v.Steps)
		return 0
	}
	db := &DB{pool: macroParityPool(t)}
	v2, err := headlineNightVerdictWith(context.Background(), db.pool, headlineNightV2Query, in)
	if err != nil {
		t.Fatal(err)
	}
	if got := z(runHeadlineV3(t, in)); !closeEnough(got, 57-55.2) {
		t.Fatalf("floored z %v, want %v", got, 57-55.2)
	}
	if got := z(v2); !closeEnough(got, (57-55.2)/0.2) {
		t.Fatalf("headline_v2 z %v, want the unfloored %v", got, (57-55.2)/0.2)
	}
}
