package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"health-receiver/internal/health"
)

// Readiness formula 4 (audit stage 2): sufficiency by count, no cap for a missing same-day
// component, the sleep z clamp, and unknown awake never imputed.

// v4Series returns a newest-first series of 21 values: today, six recent days equal to recent,
// then a baseline alternating base-spread and base+spread (population sd = spread).
func v4Series(today, recent, base, spread float64) []float64 {
	out := []float64{today}
	for i := 0; i < 6; i++ {
		out = append(out, recent)
	}
	for i := 0; i < 14; i++ {
		if i%2 == 0 {
			out = append(out, base-spread)
		} else {
			out = append(out, base+spread)
		}
	}
	return out
}

func v4Input(date string, hrv, rhr, sleep []float64) readinessScoreInput {
	return readinessScoreInput{Date: date, HRV: hrv, RHR: rhr, Sleep: sleep,
		HRVPresent: hrv != nil, RHRPresent: rhr != nil, SleepPresent: sleep != nil, Samples: 5}
}

func TestReadinessV4SufficiencyByComponentCount(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hrv := v4Series(52, 50, 50, 2)
	rhr := v4Series(54, 55, 55, 1)
	slp := v4Series(7.6, 7.5, 7.5, 0.5)
	cases := []struct {
		name            string
		hrv, rhr, sleep []float64
		status          string
		scored          bool
		components      int
	}{
		{"none", nil, nil, nil, health.ReadinessStatusNoComponents, false, 0},
		{"hrv only", hrv, nil, nil, health.ReadinessStatusInsufficientComponents, false, 1},
		{"rhr only", nil, rhr, nil, health.ReadinessStatusInsufficientComponents, false, 1},
		{"sleep only", nil, nil, slp, health.ReadinessStatusInsufficientComponents, false, 1},
		{"hrv+rhr", hrv, rhr, nil, "calculated", true, 2},
		{"hrv+sleep", hrv, nil, slp, "calculated", true, 2},
		// rhr 0.25 + sleep 0.35 is 0.6 in weight; two components score although 0.25+0.35 != 0.6 in floats.
		{"rhr+sleep", nil, rhr, slp, "calculated", true, 2},
		{"all three", hrv, rhr, slp, "calculated", true, 3},
	}
	for _, reader := range []string{"history", "morning"} {
		for _, c := range cases {
			t.Run(reader+"/"+c.name, func(t *testing.T) {
				got, err := db.readReadinessScores(context.Background(), reader, []readinessScoreInput{v4Input("2026-03-01", c.hrv, c.rhr, c.sleep)})
				if err != nil || len(got) != 1 {
					t.Fatalf("scores=%v err=%v", got, err)
				}
				p := got[0]
				if p.Status != c.status || p.HasScore() != c.scored || len(p.ComponentsPresent) != c.components {
					t.Fatalf("status=%q scored=%v components=%v, want %q %v %d", p.Status, p.HasScore(), p.ComponentsPresent, c.status, c.scored, c.components)
				}
				if !c.scored && (p.RawScore != 0 || p.DisplayScore != 0) {
					t.Fatalf("no-score row carries a score: %+v", p)
				}
				if c.scored && (p.DisplayScore < 0 || p.DisplayScore > 100) {
					t.Fatalf("score out of bounds: %+v", p)
				}
			})
		}
	}
	// The exact 0.60 case: present weight is 0.6 and it still scores.
	got, err := db.readReadinessScores(context.Background(), "history", []readinessScoreInput{v4Input("2026-03-01", nil, rhr, slp)})
	if err != nil || !got[0].HasScore() || math.Abs(got[0].PresentWeight-0.6) > 1e-9 {
		t.Fatalf("rhr+sleep at 0.60: %+v err=%v", got, err)
	}
}

// v4Detail evaluates one input with the Go evaluator and returns the clamp and cap columns.
func v4Detail(t *testing.T, db *DB, reader string, in readinessScoreInput) (zRaw, zClipped, zFinal *float64, display *int, capReason string) {
	t.Helper()
	payload, err := json.Marshal([]readinessScoreInput{in})
	if err != nil {
		t.Fatal(err)
	}
	var cap *string
	err = db.pool.QueryRow(context.Background(), readinessScoresSQL+
		`select sleep_z_raw,sleep_z_clipped,sleep_z,display_score,cap_reason from scores`, json.RawMessage(payload), reader).
		Scan(&zRaw, &zClipped, &zFinal, &display, &cap)
	if err != nil {
		t.Fatal(err)
	}
	if cap != nil {
		capReason = *cap
	}
	return
}

func TestReadinessV4SleepZClampBoundsAndPenaltiesAfterClamp(t *testing.T) {
	db, done := testDB(t)
	defer done()
	rhr := v4Series(55, 55, 55, 1)
	// Far above the baseline: the raw z (3.0) is clipped to +1.0; recent 9.0 h adds no penalty.
	zRaw, zClip, zFinal, _, _ := v4Detail(t, db, "history", v4Input("2026-03-01", nil, rhr, v4Series(9, 9, 7.5, 0.5)))
	if zRaw == nil || math.Abs(*zRaw-3) > 1e-9 || math.Abs(*zClip-1) > 1e-9 || math.Abs(*zFinal-1) > 1e-9 {
		t.Fatalf("upper clamp: raw=%v clipped=%v final=%v", zRaw, zClip, zFinal)
	}
	// Far below the baseline: raw z -9 clips to -2.5; the 3 h duration penalty -1.5 is added after.
	zRaw, zClip, zFinal, _, _ = v4Detail(t, db, "history", v4Input("2026-03-01", nil, rhr, v4Series(3, 3, 7.5, 0.5)))
	if zRaw == nil || math.Abs(*zRaw+9) > 1e-9 || math.Abs(*zClip+2.5) > 1e-9 || math.Abs(*zFinal+4) > 1e-9 {
		t.Fatalf("lower clamp: raw=%v clipped=%v final=%v", zRaw, zClip, zFinal)
	}
	// Inside the bounds nothing is clipped.
	zRaw, zClip, _, _, _ = v4Detail(t, db, "history", v4Input("2026-03-01", nil, rhr, v4Series(7.75, 7.75, 7.5, 0.5)))
	if zRaw == nil || math.Abs(*zRaw-*zClip) > 1e-9 {
		t.Fatalf("unclipped: raw=%v clipped=%v", zRaw, zClip)
	}
}

func TestReadinessV4MissingSameDayComponentRenormalizedNotCapped(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hrv := v4Series(60, 58, 50, 2)
	slp := v4Series(8, 8, 7.5, 0.5)
	rhr := v4Series(50, 50, 55, 1)
	in := v4Input("2026-03-01", hrv, rhr, slp)
	in.RHRPresent = false // the RHR series is there but nothing was measured today
	_, _, _, display, capReason := v4Detail(t, db, "morning", in)
	if display == nil || *display <= 65 || capReason != "" {
		t.Fatalf("missing same-day RHR: display=%v cap=%q, want an uncapped score above 65", display, capReason)
	}
	// A sparse HRV still caps at 65.
	in.Samples = 2
	_, _, _, display, capReason = v4Detail(t, db, "morning", in)
	if display == nil || *display > 65 || capReason != "hrv_sparse" {
		t.Fatalf("sparse HRV: display=%v cap=%q, want hrv_sparse at most 65", display, capReason)
	}
}

func TestReadinessV4HeadlineCapKeptAfterRenormalization(t *testing.T) {
	db, done := testDB(t)
	defer done()
	in := v4Input("2026-03-01", v4Series(60, 58, 50, 2), v4Series(50, 50, 55, 1), v4Series(8, 8, 7.5, 0.5))
	in.Illness = "high"
	_, _, _, display, capReason := v4Detail(t, db, "morning", in)
	if display == nil || *display > 45 || capReason != "illness_suspicion_high" {
		t.Fatalf("illness: display=%v cap=%q", display, capReason)
	}
}

// The receipt's raw headline inputs decide the headline cap. The worker model
// (hdbt_readiness_decisions.sql) runs the same readiness_headline_v4 and readiness_score_v4
// macros on the same receipt, so this result is the one it must reproduce.
func TestReadinessV4HeadlineCapFromReceiptInputs(t *testing.T) {
	db, done := testDB(t)
	defer done()
	in := v4Input("2026-03-31", v4Series(80, 70, 50, 2), v4Series(48, 50, 55, 1), v4Series(8, 8, 7.5, 0.5))
	_, _, _, display, capReason := v4Detail(t, db, "morning", in)
	if display == nil || *display <= 65 || capReason != "" {
		t.Fatalf("without headline inputs: display=%v cap=%q", display, capReason)
	}
	for n := 0; n < 30; n++ {
		v := 7 + float64(n%3)*0.25
		if n == 0 {
			v = 6.0
		}
		in.HeadlineSleep = append(in.HeadlineSleep, &v)
	}
	_, _, _, display, capReason = v4Detail(t, db, "morning", in)
	if display == nil || *display > 65 || capReason != "sleep_debt_headline" {
		t.Fatalf("with headline inputs: display=%v cap=%q, want sleep_debt_headline at most 65", display, capReason)
	}
}

// Unknown awake time is never imputed as zero (so it never reads as a good night) and never
// lowers quality or caps; a recorded zero keeps its meaning.
func TestReadinessV4UnknownAwakeIsNotImputed(t *testing.T) {
	pool := macroParityPool(t)
	ctx := context.Background()
	const date = "2026-11-02"
	// Stages that do not add up to the total: the awake time was not observed.
	staged := dailyScoreRow{date: date, slp: fp(7.5), deep: fp(1.1), rem: fp(1.6), core: fp(4.0)}
	got, err := readinessEvidenceSQL(ctx, pool, date, staged, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.SleepAwake.Present || got.SleepAwake.Value != nil {
		t.Fatalf("unknown awake imputed: %+v", got.SleepAwake)
	}
	if got.SleepQuality.Present || got.SleepQuality.Confidence == health.ReadinessConfidenceLow {
		t.Fatalf("unknown awake gave quality %+v", got.SleepQuality)
	}
	// No awake row but stages that add up to the total: the hourly cache dropped a
	// recorded zero, so it is a zero (structural zero), not unknown.
	structural := dailyScoreRow{date: date, slp: fp(7.5), deep: fp(1.1), rem: fp(1.6), core: fp(4.8)}
	got, err = readinessEvidenceSQL(ctx, pool, date, structural, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got.SleepAwake.Present || got.SleepAwake.Value == nil || *got.SleepAwake.Value != 0 || !got.SleepQuality.Present {
		t.Fatalf("structural zero awake: awake %+v quality %+v", got.SleepAwake, got.SleepQuality)
	}
	recorded := staged
	recorded.awake = fp(0)
	got, err = readinessEvidenceSQL(ctx, pool, date, recorded, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got.SleepAwake.Present || got.SleepAwake.Value == nil || *got.SleepAwake.Value != 0 {
		t.Fatalf("recorded zero awake lost: %+v", got.SleepAwake)
	}
	if !got.SleepQuality.Present {
		t.Fatalf("recorded zero awake: quality %+v", got.SleepQuality)
	}
}

// A no-score history day stays NULL in daily_scores and is left out of the history response.
func TestReadinessV4HistoryNullStaysNull(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `insert into daily_scores(date,readiness) values('2026-03-01',72),('2026-03-02',null)`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `select count(*) from daily_scores where readiness is null and date='2026-03-02'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("null readiness row: n=%d err=%v", n, err)
	}
	points := []health.ReadinessPoint{{Date: "2026-03-01", Score: 72}, {Date: "2026-03-02", NoScore: true}}
	scored := health.ScoredReadinessPoints(points)
	if len(scored) != 1 || scored[0].Date != "2026-03-01" {
		t.Fatalf("scored points = %+v", scored)
	}
	body, err := json.Marshal(scored)
	if err != nil || string(body) == "" || fmt.Sprint(len(scored)) != "1" {
		t.Fatalf("history body %s err=%v", body, err)
	}
}

// PostgreSQL least() ignores NULL: without explicit guards a no-score day with a
// sparse HRV, a low-quality night or an illness flag would gain 65, 45 or 0.
func TestReadinessV4NoScoreStaysNullThroughEveryCap(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hrv := v4Series(52, 50, 50, 2)
	for _, tc := range []struct {
		name string
		mod  func(*readinessScoreInput)
	}{
		{"sparse hrv", func(in *readinessScoreInput) { in.Samples = 2 }},
		{"provisional hrv", func(in *readinessScoreInput) { in.Provisional = true }},
		{"low quality", func(in *readinessScoreInput) { in.LowQuality = true }},
		{"illness high", func(in *readinessScoreInput) { in.Illness = "high" }},
		{"all caps", func(in *readinessScoreInput) { in.Samples, in.LowQuality, in.Illness = 2, true, "moderate" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := v4Input("2026-03-01", hrv, nil, nil)
			tc.mod(&in)
			_, _, _, display, capReason := v4Detail(t, db, "morning", in)
			if display != nil || capReason != "" {
				t.Fatalf("insufficient components: display=%v cap=%q, want NULL and no cap", display, capReason)
			}
		})
	}
}
