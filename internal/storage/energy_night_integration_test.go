package storage

import (
	"context"
	"math"
	"testing"

	"health-receiver/internal/health"
)

func seedEnergyNights(t *testing.T, db *DB) {
	t.Helper()
	seedV5Fixture(t, db, v5Last, 45, 0)
	if _, err := db.pool.Exec(context.Background(), `update metric_points set qty = qty +
		(((date::timestamptz at time zone 'UTC' + interval '6 hours')::date - date '2036-01-01') % 6) * 2
		where metric_name = 'heart_rate'`); err != nil {
		t.Fatal(err)
	}
}

// Energy's HRV z and heart-rate z (stage 4.C) are the night-series z_today (mean/SD) and come from the shared baseline.
func TestEnergyNightVitalsEqualSharedBaselineZ(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	seedEnergyNights(t, db)
	data := &health.RawMetrics{LastDate: v5Last}
	if err := db.attachNightVitals(ctx, data); err != nil {
		t.Fatal(err)
	}
	if data.EnergyNight == nil || data.EnergyNight.HRVZ == nil || data.EnergyNight.RHRZ == nil || data.EnergyNight.RHRBase == nil {
		t.Fatalf("energy night inputs: %+v", data.EnergyNight)
	}
	series, err := db.NightSeriesContext(ctx, subtractDays(v5Last, 32), v5Last)
	if err != nil {
		t.Fatal(err)
	}
	wantH := series.Baseline(v5Last, health.NightChannelHRV).ZToday(health.NightEstimatorMeanSD)
	wantR := series.Baseline(v5Last, health.NightChannelHR).ZToday(health.NightEstimatorMeanSD)
	if math.Abs(*data.EnergyNight.HRVZ-*wantH) > 1e-9 || math.Abs(*data.EnergyNight.RHRZ-*wantR) > 1e-9 {
		t.Fatalf("energy z %v %v, ZToday %v %v", *data.EnergyNight.HRVZ, *data.EnergyNight.RHRZ, *wantH, *wantR)
	}

	// Note: the readiness comparison (formula 5 here, formula 6 after unit 4.F) is deliberately not asserted; the
	// contract is the shared baseline's ZToday.
}

// No night for the date: the components are absent, not 0 and not a daily-mean fallback.
func TestEnergyNightVitalsAbsentWithoutNight(t *testing.T) {
	db, done := testDB(t)
	defer done()
	seedEnergyNights(t, db)
	data := &health.RawMetrics{LastDate: addDaysText(v5Last, 3)}
	if err := db.attachNightVitals(t.Context(), data); err != nil {
		t.Fatal(err)
	}
	if e := data.EnergyNight; e == nil || e.HRVZ != nil || e.RHRZ != nil || e.RHRBase != nil {
		t.Fatalf("no night must give no z: %+v", e)
	}
}

type legacyRun struct {
	hrvZ    *float64
	stress  int
	verdict string
}

func runLegacyBank(t *testing.T, db *DB, hrvZ, rhrZ *float64) legacyRun {
	t.Helper()
	nine := func(v float64) []float64 { return []float64{v, v, v, v, v, v, v, v, v} }
	var r legacyRun
	var rhrBase *float64
	var e health.EnergyBank
	var reason string
	base := 55.0
	if err := db.pool.QueryRow(context.Background(), legacyBankSQL+" "+legacyBankSelectSQL,
		90, "", nine(8), nine(40), nine(55), 0.0, 0.0, 0.0, 0.0, hrvZ, rhrZ, &base).Scan(
		&e.Capacity, &e.Current, &e.DrainSoFar, &e.Strain, &r.stress, &r.hrvZ, &rhrBase, &r.verdict, &reason); err != nil {
		t.Fatal(err)
	}
	return r
}

func f(v float64) *float64 { return &v }

// An absent z behaves like a missing input: no stress, no HRV gate, the bank decides. A strongly low HRV z
// is 'rest' by itself, which is why a "limited" night is capped before it reaches the bank (S4-8).
func TestEnergyLegacyBankNightZ(t *testing.T) {
	db, done := testDB(t)
	defer done()
	if r := runLegacyBank(t, db, nil, nil); r.hrvZ != nil || r.stress != 0 || r.verdict != "moderate" {
		t.Fatalf("absent z: %+v", r)
	}
	if r := runLegacyBank(t, db, f(-2), nil); r.verdict != "rest" || r.hrvZ == nil || *r.hrvZ != -2 || r.stress != 100 {
		t.Fatalf("strong low HRV z alone: %+v", r)
	}
	if r := runLegacyBank(t, db, f(health.EnergyLimitedHRVZCap), nil); r.verdict != "active_recovery" {
		t.Fatalf("capped limited HRV z must not be rest: %+v", r)
	}
}

// S4-8 end to end: HRV of 3 samples with a normal heart rate never gives 'rest' on its own.
func TestEnergyLimitedHRVDoesNotForceRest(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hrv := make([]health.NightObservation, 0, 30)
	hr := make([]health.NightObservation, 0, 30)
	for i := 0; i < 30; i++ {
		d := subtractDays("2026-12-10", i)
		v, h := 50.0+float64(i%5), 55.0+float64(i%3)
		q := "final"
		if i == 0 {
			v, q = 30, "limited"
		}
		hrv = append(hrv, health.NightObservation{Date: d, Channel: health.NightChannelHRV, Value: v, Source: "w", Epoch: "e", Method: "sdnn", Quality: q})
		hr = append(hr, health.NightObservation{Date: d, Channel: health.NightChannelHR, Value: h, Source: "w", Epoch: "e", Method: "min"})
	}
	n := health.BuildEnergyNightVitals(&hrv[0], health.BuildNightBaseline(health.NightChannelHRV, "2026-12-10", hrv), &hr[0], health.BuildNightBaseline(health.NightChannelHR, "2026-12-10", hr))
	if n.HRVZ == nil || !n.HRVCapped {
		t.Fatalf("expected a capped z: %+v", n)
	}
	if r := runLegacyBank(t, db, n.HRVZ, n.RHRZ); r.verdict == "rest" {
		t.Fatalf("limited HRV alone gave rest: %+v", r)
	}
}
