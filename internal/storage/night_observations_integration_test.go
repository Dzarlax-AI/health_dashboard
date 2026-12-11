package storage

import (
	"encoding/json"
	"math"
	"testing"

	"health-receiver/internal/health"
)

// NightSeriesContext (stage 4, unit 4.0): one call returns every night of the range, and the shared
// baseline's z of the night of D equals the z formula 6 computes for the same date
// (HRV on the ln scale on both sides; heart rate linear).
func TestNightSeriesContextMatchesReadinessV6Z(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	seedV5Fixture(t, db, v5Last, 45, 0)
	// Spreads well above the floors: heart rate varies by wake date (0..10 bpm); HRV already varies by
	// 2 ms steps (population sd about 2.8 ms, about 0.07 in ln units, against the ln floor of ln(1.05) = 0.049).
	if _, err := db.pool.Exec(ctx, `update metric_points set qty = qty +
		(((date::timestamptz at time zone 'UTC' + interval '6 hours')::date - date '2036-01-01') % 6) * 2
		where metric_name = 'heart_rate'`); err != nil {
		t.Fatal(err)
	}
	from := subtractDays(v5Last, 32)
	series, err := db.NightSeriesContext(ctx, from, v5Last)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= 32; i++ {
		d := subtractDays(v5Last, i)
		for _, ch := range []string{health.NightChannelHR, health.NightChannelHRV} {
			if series.Observation(d, ch) == nil {
				t.Fatalf("no %s observation for %s", ch, d)
			}
		}
	}
	if series.Observation(subtractDays(v5Last, 40), health.NightChannelHR) != nil || series.Observation(v5Last, "x") != nil {
		t.Fatal("out of range or unknown channel must be absent")
	}
	o := series.Observation(v5Last, health.NightChannelHRV)
	if o.Source != "Apple Watch" || o.Method != "sdnn" || o.Quality != "final" || o.N != 4 || o.Provisional ||
		o.WindowHours < 6.9 || o.WindowHours > 7.1 || o.Coverage <= 0 || o.HoursHit == 0 {
		t.Fatalf("hrv observation: %+v", o)
	}

	// Formula 6 for the same date over the same nights.
	in := nightInputFor(readinessScoreInput{Date: v5Last}, series.nights)
	payload, err := json.Marshal([]readinessScoreInput{in})
	if err != nil {
		t.Fatal(err)
	}
	var hrvZ, rhrToday, rhrBase, rhrSD *float64
	if err := db.pool.QueryRow(ctx, readinessScoresV6SQL+` select hrv_z_today, rhr_today, rhr_base, rhr_sd from scores`,
		json.RawMessage(payload), "morning").Scan(&hrvZ, &rhrToday, &rhrBase, &rhrSD); err != nil {
		t.Fatal(err)
	}
	if hrvZ == nil || rhrToday == nil || rhrBase == nil || rhrSD == nil {
		t.Fatalf("formula 6 gave no z: %v %v %v %v", hrvZ, rhrToday, rhrBase, rhrSD)
	}
	hrvB := series.Baseline(v5Last, health.NightChannelHRV)
	if hrvB.Reason != "" || hrvB.N != 23 || hrvB.Scale != health.NightScaleLn || hrvB.SD <= math.Log1p(health.NightSpreadFloorHRVFraction) {
		t.Fatalf("hrv baseline: %+v", hrvB)
	}
	if z := hrvB.ZToday(health.NightEstimatorMeanSD); z == nil || math.Abs(*z-*hrvZ) > 1e-9 {
		t.Fatalf("hrv z %v, formula 6 %v", z, *hrvZ)
	}
	hrB := series.Baseline(v5Last, health.NightChannelHR)
	if hrB.Reason != "" || hrB.N != 23 || hrB.SD <= health.NightSpreadFloorHRBpm {
		t.Fatalf("hr baseline: %+v", hrB)
	}
	wantHR := (*rhrToday - *rhrBase) / *rhrSD
	if z := hrB.ZToday(health.NightEstimatorMeanSD); z == nil || math.Abs(*z-wantHR) > 1e-9 {
		t.Fatalf("hr z %v, formula 6 %v", z, wantHR)
	}
}

// The wake date's night before the noon commitment is flagged provisional.
func TestNightSeriesProvisionalFlag(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	seedV5Fixture(t, db, v5Last, 40, 0)
	for _, q := range []string{
		`delete from completed_sleep_episode where wake_date = '` + v5Last + `'`,
		`update completed_night_sleep set capture_completeness = 'partial', finalization_state = 'provisional',
			claim_eligibility = 'ineligible' where wake_date = '` + v5Last + `'`,
		`with rec as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select m, d, 'Apple Watch', 'hr', q, 'live', 'ok', rec.id from rec cross join (values
			('sleep_core', '2036-03-19 23:00:00 +0000', 3.0::real), ('sleep_deep', '2036-03-20 02:00:00 +0000', 1.0),
			('sleep_core', '2036-03-20 03:00:00 +0000', 3.0)) v(m, d, q)`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	series, err := db.NightSeriesContext(ctx, subtractDays(v5Last, 32), v5Last)
	if err != nil {
		t.Fatal(err)
	}
	today, prev := series.Observation(v5Last, health.NightChannelHR), series.Observation(subtractDays(v5Last, 1), health.NightChannelHR)
	if today == nil || !today.Provisional || prev == nil || prev.Provisional {
		t.Fatalf("provisional flag: today=%+v prev=%+v", today, prev)
	}
}

// With a flat HRV baseline the ln spread floor binds, and formula 6 and the shared baseline agree.
func TestNightSeriesFlooredHRVZMatchesReadinessV6(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	seedV5Fixture(t, db, v5Last, 45, 0)
	series, err := db.NightSeriesContext(ctx, subtractDays(v5Last, 32), v5Last)
	if err != nil {
		t.Fatal(err)
	}
	// Flatten every night except the last: the baseline has no spread, today stays as seeded.
	for d, row := range series.nights {
		if row.HRV != nil && d != v5Last {
			row.HRV.Value = 40
		}
	}
	hrvB := series.Baseline(v5Last, health.NightChannelHRV)
	if hrvB.Reason != "" || math.Abs(hrvB.SD-math.Log1p(health.NightSpreadFloorHRVFraction)) > 1e-12 {
		t.Fatalf("expected the ln spread floor to bind, got %+v", hrvB)
	}
	in := nightInputFor(readinessScoreInput{Date: v5Last}, series.nights)
	payload, err := json.Marshal([]readinessScoreInput{in})
	if err != nil {
		t.Fatal(err)
	}
	var hrvZ *float64
	if err := db.pool.QueryRow(ctx, readinessScoresV6SQL+` select hrv_z_today from scores`,
		json.RawMessage(payload), "morning").Scan(&hrvZ); err != nil {
		t.Fatal(err)
	}
	z := hrvB.ZToday(health.NightEstimatorMeanSD)
	if hrvZ == nil || z == nil || math.Abs(*z-*hrvZ) > 1e-9 || math.Abs(*hrvZ) < 1e-6 {
		t.Fatalf("floored hrv z: shared %v, formula 6 %v", z, hrvZ)
	}
}
