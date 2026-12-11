package storage

import (
	"encoding/json"
	"math"
	"testing"

	"health-receiver/internal/health"
)

// Readiness formula 6 is formula 5 with the HRV z on the ln scale (stand 4.E). The macro is run on a synthetic
// receipt and compared with the definition: z_today = (ln today - mean ln baseline) / sd_pop ln baseline,
// z_trend = (mean ln recent - mean ln baseline) / sd_pop ln baseline, same cohort and calendar windows,
// values <= 0 left out of the ln statistics, sd < 1e-9 gives 0.
func TestReadinessV6HRVZIsOnTheLnScale(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	const day = "2026-03-31"
	cohort := func(d string, v float64) health.NightValue {
		return health.NightValue{Date: d, Value: v, N: 5, CoverageH: 7, Device: "Apple Watch", Epoch: "e2", Method: "sdnn", PointsVersion: "x"}
	}
	hr := func(d string) health.NightValue {
		return health.NightValue{Date: d, Value: 54, N: 40, CoverageH: 7, Device: "Apple Watch", Epoch: "e2", Method: "median", PointsVersion: "x"}
	}
	run := func(hrv map[int]float64) (today, trend *float64, baselineN int64) {
		var in readinessScoreInput
		in.Date, in.NightMode, in.NightHRVQuality = day, true, "final"
		in.Sleep, in.SleepPresent = []float64{7.2, 7.4, 7.0, 7.3, 7.1, 7.5, 7.2, 7.4, 7.0, 7.3, 7.1}, true
		for k := 0; k <= 29; k++ {
			d := subtractDays(day, k)
			in.NightHR = append(in.NightHR, hr(d))
			if v, ok := hrv[k]; ok {
				in.NightHRV = append(in.NightHRV, cohort(d, v))
			}
		}
		payload, err := json.Marshal([]readinessScoreInput{in})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.pool.QueryRow(ctx, readinessScoresV6SQL+` select hrv_z_today, hrv_z_trend, coalesce(hrv_baseline_n,0) from scores`,
			json.RawMessage(payload), "morning").Scan(&today, &trend, &baselineN); err != nil {
			t.Fatal(err)
		}
		return
	}
	want := func(hrv map[int]float64) (float64, float64) {
		var base, recent []float64
		for k, v := range hrv {
			if v <= 0 {
				continue
			}
			if k >= 7 {
				base = append(base, math.Log(v))
			}
			if k <= 6 {
				recent = append(recent, math.Log(v))
			}
		}
		mean := func(x []float64) float64 {
			s := 0.0
			for _, v := range x {
				s += v
			}
			return s / float64(len(x))
		}
		m := mean(base)
		ss := 0.0
		for _, v := range base {
			ss += (v - m) * (v - m)
		}
		sd := math.Max(math.Sqrt(ss/float64(len(base))), math.Log1p(0.05))
		return (math.Log(hrv[0]) - m) / sd, (mean(recent) - m) / sd
	}
	series := map[int]float64{0: 41, 1: 46, 2: 48, 3: 44, 5: 47, 6: 45, 7: 40, 8: 44, 9: 38, 11: 42, 12: 41, 13: 45,
		15: 39, 16: 43, 18: 40, 19: 42, 21: 44, 22: 41, 24: 39, 26: 42, 28: 43, 29: 40}
	z0, z1 := want(series)
	gotToday, gotTrend, _ := run(series)
	if gotToday == nil || gotTrend == nil || math.Abs(*gotToday-z0) > 1e-9 || math.Abs(*gotTrend-z1) > 1e-9 {
		t.Fatalf("ln z: got %v %v, want %v %v", gotToday, gotTrend, z0, z1)
	}

	// A baseline night of 0 ms has no logarithm: it leaves the ln statistics, the others stay as they are.
	withZero := map[int]float64{}
	for k, v := range series {
		withZero[k] = v
	}
	withZero[10] = 0
	z0, z1 = want(withZero)
	gotToday, gotTrend, _ = run(withZero)
	if gotToday == nil || gotTrend == nil || math.Abs(*gotToday-z0) > 1e-9 || math.Abs(*gotTrend-z1) > 1e-9 {
		t.Fatalf("ln z with a zero night: got %v %v, want %v %v", gotToday, gotTrend, z0, z1)
	}

	// Seven baseline nights are needed with a logarithm: six and a zero night give no HRV z.
	few := map[int]float64{0: 41, 7: 40, 8: 44, 9: 38, 10: 0, 11: 42, 12: 41, 13: 45}
	if a, b, _ := run(few); a != nil || b != nil {
		t.Fatalf("six baseline nights with a logarithm must give no z, got %v %v", a, b)
	}

	// A constant baseline has no spread: the ln floor ln(1.05) is the denominator (same as the shared night baseline).
	flat := map[int]float64{0: 50}
	for k := 7; k <= 20; k++ {
		flat[k] = 40
	}
	floored := math.Log(50.0/40.0) / math.Log1p(0.05)
	if a, b, _ := run(flat); a == nil || b == nil || math.Abs(*a-floored) > 1e-9 || math.Abs(*b-floored) > 1e-9 {
		t.Fatalf("flat baseline: got %v %v, want %v %v", a, b, floored, floored)
	}

	// Skew of the unit: the same relative rise gives the same z whatever the level (scale-free on ln).
	scaled := map[int]float64{}
	for k, v := range series {
		scaled[k] = v * 3
	}
	a, _, _ := run(series)
	b, _, _ := run(scaled)
	if a == nil || b == nil || math.Abs(*a-*b) > 1e-9 {
		t.Fatalf("ln z must not depend on the level: %v vs %v", a, b)
	}
}
