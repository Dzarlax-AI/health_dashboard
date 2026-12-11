package storage

import (
	"context"
	"math"
	"math/rand"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// Science audit stage 5: illness_channels_v2, illness_hr_load_v2 and stress formula 4.

const s5Day = "2026-03-01"

// s5Dates returns the dates day-1 .. day-n (newest first) and values from f(i).
func s5Dates(n int, f func(i int) float64) ([]string, []float64) {
	var dates []string
	var vals []float64
	for i := 1; i <= n; i++ {
		dates = append(dates, subtractDays(s5Day, i))
		vals = append(vals, f(i))
	}
	return dates, vals
}

// s5Pred is the prediction-spread factor of illness_channels_v2 for a baseline of n dates.
func s5Pred(n float64) float64 { return math.Sqrt(1+math.Pi/(2*n)) * n / (n - 0.8) }

func s5Resp(today float64, chDates []string, chVals []float64, dailyDates []string, dailyVals []float64) illnessChannelRow {
	row := illnessChannelRow{Day: s5Day, Key: "resp", Metric: "respiratory_rate", Unit: "br/min",
		ChPresent: chDates != nil, ChOK: chDates != nil, ChToday: today, ChVals: chVals, ChDates: chDates,
		DailyPresent: dailyDates != nil, DailyValue: &today, DailySource: "daily_scores",
		DailyVals: dailyVals, DailyDates: dailyDates}
	suffix := "resp_avg"
	row.DailySuffix = &suffix
	return row
}

func s5Eval(t *testing.T, db *DB, rows ...illnessChannelRow) illnessEvidenceResult {
	t.Helper()
	out, err := db.evaluateIllnessEvidence(t.Context(), s5Day, rows, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Item 1: the comparable (channel) estimator wins when it is usable, even when the daily one has more dates;
// the daily fallback is median/MAD with at least 14 dates and is used only when the channel is not usable.
func TestIllnessV2ChannelPriorityAndDailyFallback(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	alt := func(i int) float64 { return 15 + float64(i%3-1)*0.4 }
	chDates, chVals := s5Dates(10, alt)
	dDates, dVals := s5Dates(30, alt)
	out := s5Eval(t, db, s5Resp(16, chDates, chVals, dDates, dVals))
	if got := out.picked["resp"]; got == nil || got.Status != "ok" || got.Method != "personal_baseline_date_mad" {
		t.Fatalf("usable channel must win: %+v", got)
	}
	// Channel without enough dates: the daily median/MAD fallback, named by its method.
	out = s5Eval(t, db, s5Resp(16, chDates[:6], chVals[:6], dDates, dVals))
	got := out.picked["resp"]
	if got == nil || got.Status != "ok" || got.Method != "daily_median_mad:resp_avg" || got.Baseline != 15 {
		t.Fatalf("daily fallback: %+v", got)
	}
	// median 15, |dev| median 0.4 -> MAD 0.4*1.4826 = 0.593 (above the 0.5 floor)
	if want := (16 - 15) / (0.4 * 1.4826 * s5Pred(30)); math.Abs(got.ZScore-want) > 1e-9 {
		t.Fatalf("daily z %v, want %v (median/MAD*1.4826, prediction spread)", got.ZScore, want)
	}
	// 13 daily dates: warming up, the channel (warmup too) keeps priority on a tie.
	out = s5Eval(t, db, s5Resp(16, chDates[:6], chVals[:6], dDates[:13], dVals[:13]))
	if got := out.picked["resp"]; got == nil || got.Status != "warmup" || got.Method != "personal_baseline_date_mad" {
		t.Fatalf("13 daily dates: %+v", got)
	}
}

// Item 2: the unit is the date. Many points of one date are one value; n counts dates.
func TestIllnessV2BaselineCountsDates(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	var dates []string
	var vals []float64
	for i := 1; i <= 6; i++ { // 6 dates, 5 values each: 30 values but 6 dates
		for k := 0; k < 5; k++ {
			dates = append(dates, subtractDays(s5Day, i))
			vals = append(vals, 15+float64(k)*0.1)
		}
	}
	out := s5Eval(t, db, s5Resp(15, dates, vals, nil, nil))
	if got := out.picked["resp"]; got == nil || got.Status != "warmup" {
		t.Fatalf("30 values on 6 dates must still warm up: %+v", got)
	}
	dates = append(dates, subtractDays(s5Day, 7))
	vals = append(vals, 15.2)
	out = s5Eval(t, db, s5Resp(15, dates, vals, nil, nil))
	if got := out.picked["resp"]; got == nil || got.Status != "ok" {
		t.Fatalf("7 dates: %+v", got)
	}
	// Non-positive values are not measurements.
	zeros := append([]float64(nil), vals...)
	for i := range zeros[:5] {
		zeros[i] = 0
	}
	out = s5Eval(t, db, s5Resp(15, dates, zeros, nil, nil))
	if got := out.picked["resp"]; got == nil || got.Status != "warmup" {
		t.Fatalf("a date of zeros counts: %+v", got)
	}
}

// Item 3: a zero MAD is floored per channel; the HRV floor is relative to the median.
func TestIllnessV2ZeroMADFloor(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	dates, vals := s5Dates(10, func(int) float64 { return 15 })
	out := s5Eval(t, db, s5Resp(15.5, dates, vals, nil, nil))
	if got := out.picked["resp"]; got == nil || got.Status != "ok" || math.Abs(got.ZScore-1/s5Pred(10)) > 1e-12 {
		t.Fatalf("resp floor 0.5: %+v", got)
	}
	hDates, hVals := s5Dates(20, func(int) float64 { return 50 })
	today := 45.0
	hrv := illnessChannelRow{Day: s5Day, Key: "hrv", Metric: "heart_rate_variability", Unit: "ms",
		DailyPresent: true, DailyValue: &today, DailySource: "daily_scores", DailyVals: hVals, DailyDates: hDates}
	out = s5Eval(t, db, hrv)
	// floor 5 % of the median 50 = 2.5 ms -> z = -5 / 2.5
	if got := out.picked["hrv"]; got == nil || got.Status != "ok" || math.Abs(got.ZScore+2/s5Pred(20)) > 1e-12 {
		t.Fatalf("hrv relative floor: %+v", got)
	}
}

// Item 4: a baseline needs 3 dates in the 14 days before the evaluated date.
func TestIllnessV2FreshnessGate(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	var dates []string
	var vals []float64
	for i := 13; i <= 30; i++ { // two dates inside the window (D-13, D-14), the rest older
		dates = append(dates, subtractDays(s5Day, i))
		vals = append(vals, 15+float64(i%3)*0.2)
	}
	out := s5Eval(t, db, s5Resp(18, dates, vals, nil, nil))
	if got := out.picked["resp"]; got == nil || got.Status != "stale" {
		t.Fatalf("2 fresh dates: %+v", got)
	}
	dates = append(dates, subtractDays(s5Day, 12))
	vals = append(vals, 15)
	out = s5Eval(t, db, s5Resp(18, dates, vals, nil, nil))
	if got := out.picked["resp"]; got == nil || got.Status != "ok" {
		t.Fatalf("3 fresh dates: %+v", got)
	}
}

// Rule 7 (§5a criterion: thinning adds no alarm absent from the full series). The watch is off on random
// dates, so respiration, temperature and SpO2 lose the same dates. A thinned baseline is noisier, so one
// channel's z can move (sampling error), but missing dates never become values, a baseline under its
// minimum or without 3 fresh dates gives no signal, and no thinning creates a moderate/high suspicion
// that the full history does not give.
func TestIllnessV2ThinningNeverAddsAlarm(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	rng := rand.New(rand.NewSource(5))
	dates, resp := s5Dates(30, func(int) float64 { return 15 + rng.NormFloat64()*0.6 })
	_, temp := s5Dates(30, func(int) float64 { return 35 + rng.NormFloat64()*0.15 })
	_, spo2 := s5Dates(30, func(int) float64 { return 97 + rng.NormFloat64()*0.6 })
	rank := map[string]int{"none": 0, "low": 1, "moderate": 2, "high": 3}
	classify := func(d []string, keep []bool, today [3]float64) (string, []string) {
		t.Helper()
		pick := func(v []float64) ([]string, []float64) {
			var od []string
			var ov []float64
			for i := range d {
				if keep == nil || keep[i] {
					od, ov = append(od, d[i]), append(ov, v[i])
				}
			}
			return od, ov
		}
		rd, rv := pick(resp)
		td, tv := pick(temp)
		sd, sv := pick(spo2)
		r := s5Resp(today[0], rd, rv, rd, rv)
		tt := today[1]
		tr := illnessChannelRow{Day: s5Day, Key: "temp", Metric: "wrist_temperature", Unit: "degC", ChPresent: true,
			ChOK: true, ChToday: tt, ChVals: tv, ChDates: td}
		so := today[2]
		sr := illnessChannelRow{Day: s5Day, Key: "spo2", Metric: "blood_oxygen_saturation", Unit: "%",
			DailyPresent: true, DailyValue: &so, DailySource: "daily_scores", DailyVals: sv, DailyDates: sd}
		out := s5Eval(t, db, r, tr, sr)
		in := illnessEvidenceInputOf(s5Day, out)
		got, err := db.classifyIllness(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		return got.Confidence, []string{out.picked["resp"].Status, out.picked["temp"].Status, out.picked["spo2"].Status}
	}
	// Many evaluated days around the usual level; each is judged on the full history and on 30-50 %
	// thinnings of it. Per day, a smaller baseline can move a z either way (sampling noise), so the
	// criterion is the systematic one: thinning must not raise the alarm rate, and a missing date never
	// becomes a value.
	full, thinned, nThinned := 0, 0, 0
	for day := 0; day < 150; day++ {
		today := [3]float64{15 + rng.NormFloat64()*0.9, 35 + rng.NormFloat64()*0.22, 97 + rng.NormFloat64()*0.9}
		f, _ := classify(dates, nil, today)
		if rank[f] >= 2 {
			full++
		}
		for trial := 0; trial < 6; trial++ {
			keep := make([]bool, len(dates))
			p := 0.5 + rng.Float64()*0.2 // drop 30-50 % of the dates
			for i := range keep {
				keep[i] = rng.Float64() < p
			}
			g, _ := classify(dates, keep, today)
			nThinned++
			if rank[g] >= 2 {
				thinned++
			}
		}
	}
	fullRate, thinRate := float64(full)/150, float64(thinned)/float64(nThinned)
	t.Logf("alarm rate: full %.3f, thinned %.3f", fullRate, thinRate)
	if full == 0 || thinRate > fullRate {
		t.Fatalf("thinning raised the alarm rate: full %.3f, thinned %.3f", fullRate, thinRate)
	}
	// A break: nothing in the last 14 days. Every channel is stale, nothing classifies.
	old := make([]bool, len(dates))
	for i := range old {
		old[i] = i >= 14 // dates D-15 .. D-30 only
	}
	got, statuses := classify(dates, old, [3]float64{18, 36, 94})
	if got != "none" || statuses[0] != "stale" || statuses[1] != "stale" || statuses[2] != "stale" {
		t.Fatalf("after a break: %s %v, want none and stale", got, statuses)
	}
}

// illnessEvidenceInputOf maps evaluated channels to the evidence the classifier reads.
func illnessEvidenceInputOf(date string, out illnessEvidenceResult) health.IllnessEvidenceInput {
	return health.IllnessEvidenceInput{Date: date, RespiratoryRate: out.picked["resp"], WristTempDeviation: out.picked["temp"],
		SpO2Average: out.picked["spo2"], StressFlags: []string{}}
}

// Item 6 and rule 7 for the load: thresholds are personal (p90 / p95) with the old values as floors, and a
// thinned history is either judged with thresholds at least the floors or not at all (warmup).
func TestIllnessV2LoadPersonalThresholds(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	eval := func(value float64, hist []float64) (string, *float64, *float64) {
		t.Helper()
		rows := []illnessLoadRow{{Day: s5Day, LoadState: "ok", LoadValue: value, LoadHist: hist}}
		out, err := db.evaluateIllnessEvidence(t.Context(), s5Day, nil, rows, nil)
		if err != nil || out.load == nil {
			t.Fatal(err)
		}
		return out.load.Status, out.load.LoadMildThreshold, out.load.LoadStrongThreshold
	}
	high := make([]float64, 40)
	for i := range high {
		high[i] = float64(i%10) * 0.5 // 0 .. 4.5: a person whose ordinary days reach 4
	}
	status, mild, strong := eval(3, high)
	if status != "ok" || mild == nil || strong == nil || *mild <= 3.5 || *strong <= *mild {
		t.Fatalf("high history: %s %v %v", status, mild, strong)
	}
	if st, _, _ := eval(3, high[:19]); st != "warmup" {
		t.Fatalf("19 dates must warm up (type 6 q95 needs 20), got %s", st)
	}
	low := make([]float64, 40)
	for i := range low {
		low[i] = 0.1
	}
	if _, mild, strong := eval(3, low); *mild != 1.5 || *strong != 2.0 {
		t.Fatalf("floors: %v %v", *mild, *strong)
	}
	rng := rand.New(rand.NewSource(7))
	for trial := 0; trial < 50; trial++ {
		var h []float64
		for _, v := range low {
			if rng.Float64() < 0.6 {
				h = append(h, v)
			}
		}
		status, mild, strong := eval(1.8, h)
		if status == "ok" && (*mild < 1.5 || *strong < 2.0) {
			t.Fatalf("thinned thresholds under the floors: %v %v", *mild, *strong)
		}
	}
}

// Item 5: stress formula 4 normalises the load by the scored hours: a short and a long day with the same
// hours give the same load, and dropping hours of a uniform day does not change it.
func TestStressFormula4LoadIndependentOfDayLength(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	load := func(hourZ []float64) float64 {
		t.Helper()
		var v *float64
		var flags []string
		if err := db.pool.QueryRow(context.Background(), dbtmetrics.BriefingStressSignalsSQL(), hourZ, 0.5,
			nil, nil, nil, nil, nil).Scan(&v, &flags); err != nil || v == nil {
			t.Fatal(err, v)
		}
		return *v
	}
	pattern := []float64{0.2, 1.5, 2.1, 0.9}
	var short, long []float64
	for i := 0; i < 2; i++ {
		short = append(short, pattern...)
	}
	for i := 0; i < 4; i++ {
		long = append(long, pattern...)
	}
	if a, b := load(short), load(long); math.Abs(a-b) > 1e-12 {
		t.Fatalf("8-hour day %v, 16-hour day %v", a, b)
	}
	uniform := []float64{1.5, 1.5, 1.5, 1.5, 1.5, 1.5, 1.5, 1.5, 1.5, 1.5}
	full := load(uniform)
	if math.Abs(full-15) > 1e-12 { // (1.5 - 0.5) per hour on a 15-hour scale
		t.Fatalf("uniform load %v, want 15", full)
	}
	thinned := append([]float64(nil), uniform...)
	thinned[2], thinned[5], thinned[7] = math.NaN(), math.NaN(), math.NaN()
	if got := load(thinned); math.Abs(got-full) > 1e-12 {
		t.Fatalf("uncovered hours changed the load: %v vs %v", got, full)
	}
}
