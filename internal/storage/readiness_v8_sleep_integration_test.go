package storage

import (
	"encoding/json"
	"math"
	"testing"

	"health-receiver/internal/health"
)

// Readiness formula 8 (science audit stage 7): the sleep component of formula 7 without the long-sleep penalty
// (sleep #11, hrv P10).

type v8SleepRow struct {
	Raw              *int
	SleepZ           *float64
	DurationPenalty  *float64
	SleepRecent      *float64
	SleepContributed *float64
}

func scoreSleepRow(t *testing.T, db *DB, sql string, in readinessScoreInput) v8SleepRow {
	t.Helper()
	payload, err := json.Marshal([]readinessScoreInput{in})
	if err != nil {
		t.Fatal(err)
	}
	var r v8SleepRow
	if err := db.pool.QueryRow(t.Context(), sql+` select raw_score, sleep_z, sleep_duration_penalty::float8, sleep_recent,
		sleep_contribution from scores`, json.RawMessage(payload), "morning").
		Scan(&r.Raw, &r.SleepZ, &r.DurationPenalty, &r.SleepRecent, &r.SleepContributed); err != nil {
		t.Fatal(err)
	}
	return r
}

// v8NightInput is a formula 7/8 receipt with steady night heart rate and HRV and the given sleep series
// (newest first).
func v8NightInput(sleep []float64) readinessScoreInput {
	hr, hrv := map[int]float64{}, map[int]float64{}
	for age := 0; age <= 29; age++ {
		hr[age] = 55 + float64(age%3)
		hrv[age] = 42 + float64(age%4)
	}
	in := v7Input(hr, hrv)
	in.Sleep = sleep
	return in
}

// v8SleepSeries is 7 recent nights of recent hours (positions 1..7) followed by a baseline of 13 ordinary nights.
func v8SleepSeries(recent float64) []float64 {
	out := []float64{}
	for i := 0; i < 7; i++ {
		out = append(out, recent)
	}
	return append(out, 7.2, 7.4, 7.0, 7.3, 7.1, 7.5, 7.2, 7.4, 7.0, 7.3, 7.1, 7.2, 7.4)
}

// A week of 10.5 h nights: formula 7 subtracts the long-sleep penalty (-1 z), formula 8 does not, and in formula
// 8 a long week never scores below an ordinary week with the same heart rate and HRV.
func TestReadinessV8LongSleepIsNotPenalized(t *testing.T) {
	db, done := testDB(t)
	defer done()
	long := v8NightInput(v8SleepSeries(10.5))
	v7 := scoreSleepRow(t, db, readinessScoresV7SQL, long)
	v8 := scoreSleepRow(t, db, readinessScoresV8SQL, long)
	if v7.DurationPenalty == nil || *v7.DurationPenalty != -1 {
		t.Fatalf("precondition: formula 7 penalizes a 10.5 h week with -1, got %v", v7.DurationPenalty)
	}
	if v8.DurationPenalty == nil || *v8.DurationPenalty != 0 {
		t.Fatalf("formula 8 long-sleep penalty %v, want 0", v8.DurationPenalty)
	}
	if v7.SleepZ == nil || v8.SleepZ == nil || *v8.SleepZ-*v7.SleepZ != 1 {
		t.Fatalf("sleep z formula 7 %v, formula 8 %v: want exactly the removed penalty between them", v7.SleepZ, v8.SleepZ)
	}
	ordinary := scoreSleepRow(t, db, readinessScoresV8SQL, v8NightInput(v8SleepSeries(7.25)))
	if v8.Raw == nil || ordinary.Raw == nil || *v8.Raw < *ordinary.Raw {
		t.Fatalf("formula 8: long week scored %v, ordinary week %v; long sleep must not lower the score", v8.Raw, ordinary.Raw)
	}
	for _, h := range []float64{9.5, 9.7, 10, 12} {
		r := scoreSleepRow(t, db, readinessScoresV8SQL, v8NightInput(v8SleepSeries(h)))
		if r.DurationPenalty == nil || *r.DurationPenalty != 0 {
			t.Fatalf("formula 8 at a %.1f h week: penalty %v, want 0", h, r.DurationPenalty)
		}
	}
	// Short sleep keeps its penalty.
	short := scoreSleepRow(t, db, readinessScoresV8SQL, v8NightInput(v8SleepSeries(5.2)))
	if short.DurationPenalty == nil || *short.DurationPenalty != -1 {
		t.Fatalf("formula 8 at a 5.2 h week: penalty %v, want -1", short.DurationPenalty)
	}
}

type v8SleepZRow struct {
	ZRaw, Base, SD, Today, Prior6 *float64
	ZToday, ZTrend                *float64
}

func scoreSleepZ(t *testing.T, db *DB, sql string, in readinessScoreInput) v8SleepZRow {
	t.Helper()
	payload, err := json.Marshal([]readinessScoreInput{in})
	if err != nil {
		t.Fatal(err)
	}
	extra := `, null::float8, null::float8, null::float8`
	if sql == readinessScoresV8SQL {
		extra = `, sleep_z_today, sleep_z_trend, sleep_prior6`
	}
	var r v8SleepZRow
	if err := db.pool.QueryRow(t.Context(), sql+` select sleep_z_raw, sleep_base, sleep_sd, sleep_today`+extra+` from scores`,
		json.RawMessage(payload), "morning").Scan(&r.ZRaw, &r.Base, &r.SD, &r.Today, &r.ZToday, &r.ZTrend, &r.Prior6); err != nil {
		t.Fatal(err)
	}
	return r
}

// Science audit sleep #14 (d): today's night is counted once. Changing only today's night moves the formula 8 sleep
// z by exactly 0.6*delta/sd (formula 7: (0.6 + 0.4/7)*delta/sd, today was also in the 7-night mean), and the trend
// term is the mean of the six previous nights.
func TestReadinessV8CountsTodaysNightOnce(t *testing.T) {
	db, done := testDB(t)
	defer done()
	series := func(today float64) []float64 {
		return append([]float64{today, 7.0, 7.4, 6.9, 7.3, 7.1, 7.2}, 7.2, 7.4, 7.0, 7.3, 7.1, 7.5, 7.2, 7.4, 7.0, 7.3, 7.1, 7.2, 7.4)
	}
	const delta = 0.5
	a8 := scoreSleepZ(t, db, readinessScoresV8SQL, v8NightInput(series(7.0)))
	b8 := scoreSleepZ(t, db, readinessScoresV8SQL, v8NightInput(series(7.0+delta)))
	a7 := scoreSleepZ(t, db, readinessScoresV7SQL, v8NightInput(series(7.0)))
	b7 := scoreSleepZ(t, db, readinessScoresV7SQL, v8NightInput(series(7.0+delta)))
	for _, r := range []v8SleepZRow{a8, b8, a7, b7} {
		if r.ZRaw == nil || r.SD == nil || r.Base == nil || *r.SD < 1e-9 {
			t.Fatalf("no sleep z: %+v", r)
		}
	}
	if *a8.SD != *b8.SD || *a8.Base != *b8.Base {
		t.Fatal("precondition: the baseline must not depend on today's night")
	}
	sd := *a8.SD
	if got, want := *b8.ZRaw-*a8.ZRaw, 0.6*delta/sd; math.Abs(got-want) > 1e-9 {
		t.Fatalf("formula 8: today's night moved z by %v, want 0.6*delta/sd = %v", got, want)
	}
	if got, want := *b7.ZRaw-*a7.ZRaw, (0.6+0.4/7)*delta/sd; math.Abs(got-want) > 1e-9 {
		t.Fatalf("precondition: formula 7 counted today twice, moved z by %v, want %v", got, want)
	}
	prior := (7.0 + 7.4 + 6.9 + 7.3 + 7.1 + 7.2) / 6
	if a8.Prior6 == nil || math.Abs(*a8.Prior6-prior) > 1e-9 || a8.ZTrend == nil || *a8.ZTrend != *b8.ZTrend ||
		math.Abs(*a8.ZTrend-(prior-*a8.Base)/sd) > 1e-9 {
		t.Fatalf("trend term: prior6 %v trend %v / %v, want the six previous nights", a8.Prior6, a8.ZTrend, b8.ZTrend)
	}
	if a8.ZToday == nil || math.Abs(*a8.ZRaw-(0.6**a8.ZToday+0.4**a8.ZTrend)) > 1e-9 {
		t.Fatalf("z raw %v is not 0.6*today %v + 0.4*trend %v", *a8.ZRaw, a8.ZToday, a8.ZTrend)
	}
	// The explanation reads the same terms (macro rows carry them; formula 8 is the current night formula).
	in := v8NightInput(series(7.0 + delta))
	rows, err := db.readReadinessMacroRows(t.Context(), "morning", []readinessScoreInput{in}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if r := rows[0]; r.SleepZToday == nil || r.SleepZTrend == nil || math.Abs(*r.SleepZTrend-*b8.ZTrend) > 1e-12 ||
		math.Abs(*r.SleepZToday-*b8.ZToday) > 1e-12 {
		t.Fatalf("explanation rows sleep terms %v %v, want %v %v", r.SleepZToday, r.SleepZTrend, b8.ZToday, b8.ZTrend)
	}
	calc, err := db.readReadinessExplanationCalc(t.Context(), rows[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range calc.Components {
		if c.Key != "sleep" {
			continue
		}
		found = true
		var sum float64
		for _, term := range c.ZTerms {
			if term.Key == "today_vs_baseline" || term.Key == "recent7_vs_baseline" {
				sum += term.Z * term.Coefficient
			}
		}
		if math.Abs(sum-*b8.ZRaw) > 1e-9 {
			t.Fatalf("explanation sleep terms sum to %v, score z raw %v", sum, *b8.ZRaw)
		}
	}
	if !found {
		t.Fatal("explanation has no sleep component")
	}
}

func TestReadinessV8DeepShareDoesNotCapMorning(t *testing.T) {
	e := &health.ReadinessEvidenceInput{IllnessConfidence: "high"}
	e.SleepQuality.Present = true
	e.SleepQuality.Confidence = health.ReadinessConfidenceLow
	in := morningReadinessInput(&health.RawMetrics{NightWindow: true, ReadinessEvidence: e})
	if in.LowQuality || in.Illness != "high" {
		t.Fatal("deep share must not cap new night scores or suppress illness evidence")
	}
}
