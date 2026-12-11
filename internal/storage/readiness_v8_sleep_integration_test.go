package storage

import (
	"encoding/json"
	"testing"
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
