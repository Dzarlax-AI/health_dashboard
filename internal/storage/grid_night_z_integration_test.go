package storage

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"testing"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// The grid night z (dbt macro grid_night_z_v1) must equal the Go night
// baseline and Energy inputs on every date: same window, cohort, freshness,
// floors, ln scale and limited-HRV cap.
func TestGridNightZMatchesGo(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	rng := rand.New(rand.NewSource(7))
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var hr, hrv []health.NightObservation
	for i := 0; i < 160; i++ {
		d := start.AddDate(0, 0, i).Format("2006-01-02")
		if rng.Float64() < 0.25 || (i > 70 && i < 90) { // gaps and a break (stale baselines)
			continue
		}
		cohort := "Watch"
		if i > 120 {
			cohort = "Watch2" // a new cohort warms up again
		}
		q := "final"
		if rng.Float64() < 0.2 {
			q = "limited"
		}
		v := 40 + rng.NormFloat64()*8
		if i%37 == 0 {
			v = 0 // not a measurement
		}
		hrv = append(hrv, health.NightObservation{Date: d, Channel: "hrv", Value: v, Source: cohort, Quality: q})
		if rng.Float64() < 0.9 {
			r := 55 + rng.NormFloat64()*(0.2+float64(i%3))
			hr = append(hr, health.NightObservation{Date: d, Channel: "hr", Value: r, Source: cohort})
		}
	}
	if _, err := db.pool.Exec(ctx, `create temp table grid_obs_t (date text, channel text, value float8, cohort text, quality text, picked boolean default true)`); err != nil {
		t.Fatal(err)
	}
	for _, o := range append(append([]health.NightObservation{}, hr...), hrv...) {
		if _, err := db.pool.Exec(ctx, `insert into grid_obs_t(date,channel,value,cohort,quality) values ($1,$2,$3,$4,$5)`, o.Date, o.Channel, o.Value, o.Cohort(), o.Quality); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.pool.Query(ctx, `select date, hrv_z, rhr_z, hrv_capped from (`+dbtmetrics.GridNightZSQL("grid_obs_t")+`) z`)
	if err != nil {
		t.Fatal(err)
	}
	type zrow struct {
		hrv, rhr *float64
		capped   bool
	}
	got := map[string]zrow{}
	for rows.Next() {
		var d string
		var r zrow
		if err := rows.Scan(&d, &r.hrv, &r.rhr, &r.capped); err != nil {
			t.Fatal(err)
		}
		got[d] = r
	}
	rows.Close()
	find := func(obs []health.NightObservation, d string) *health.NightObservation {
		for i := range obs {
			if obs[i].Date == d && obs[i].Value > 0 {
				return &obs[i]
			}
		}
		return nil
	}
	same := func(a, b *float64) bool {
		if a == nil || b == nil {
			return a == nil && b == nil
		}
		return math.Abs(*a-*b) < 1e-9
	}
	show := func(p *float64) string {
		if p == nil {
			return "nil"
		}
		return fmt.Sprintf("%.6f", *p)
	}
	checked, withZ := 0, 0
	for i := 0; i < 160; i++ {
		d := start.AddDate(0, 0, i).Format("2006-01-02")
		ho, ro := find(hrv, d), find(hr, d)
		var want health.EnergyNightVitals
		if ho != nil || ro != nil {
			want = health.BuildEnergyNightVitals(ho, health.BuildNightBaseline("hrv", d, hrv), ro, health.BuildNightBaseline("hr", d, hr))
		}
		g := got[d]
		if !same(g.hrv, want.HRVZ) || !same(g.rhr, want.RHRZ) || g.capped != want.HRVCapped {
			t.Errorf("%s: sql hrv=%s rhr=%s capped=%v, go hrv=%s rhr=%s capped=%v", d, show(g.hrv), show(g.rhr), g.capped, show(want.HRVZ), show(want.RHRZ), want.HRVCapped)
		}
		checked++
		if want.HRVZ != nil || want.RHRZ != nil {
			withZ++
		}
	}
	if withZ < 40 {
		t.Fatalf("fixture too thin: %d of %d dates have a z", withZ, checked)
	}
}
