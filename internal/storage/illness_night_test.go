package storage

import (
	"context"
	"math"
	"strings"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// Illness pulse and HRV channels on the shared night series (science audit, stage 4, unit 4.A).

// seedNightsOn writes a complete night (episode 23:00-06:00 UTC, a heart rate point every 5 minutes, four
// SDNN points of one receipt) for each wake date of days.
func seedNightsOn(t *testing.T, db *DB, days ...string) {
	t.Helper()
	if len(days) == 0 {
		return
	}
	lo, hi := days[0], days[0]
	quoted := make([]string, len(days))
	for i, d := range days {
		quoted[i] = "'" + d + "'"
		lo, hi = min(lo, d), max(hi, d)
	}
	seedNightVitals(t, db, lo, hi, "day::text in ("+strings.Join(quoted, ",")+")", "'e1'",
		`((day-1)::text||' 23:00:00+00')::timestamptz`, `(day::text||' 06:00:00+00')::timestamptz`)
	analyzeV5(t, db)
}

// shiftNight moves the pulse and the SDNN points of the night that wakes on day.
func shiftNight(t *testing.T, db *DB, day string, hrDelta, hrvDelta float64) {
	t.Helper()
	for metric, delta := range map[string]float64{"heart_rate": hrDelta, "heart_rate_variability": hrvDelta} {
		if _, err := db.pool.Exec(t.Context(), `update metric_points set qty = qty + $2::float8
			where metric_name = $3 and date >= ($1::date - 1)::text || ' 23:00:00 +0000' and date <= $1::text || ' 06:00:00 +0000'`,
			day, delta, metric); err != nil {
			t.Fatal(err)
		}
	}
}

// setNight pins the pulse and the SDNN points of the night that wakes on day to constant values.
func setNight(t *testing.T, db *DB, day string, hr, hrv float64) {
	t.Helper()
	for metric, v := range map[string]float64{"heart_rate": hr, "heart_rate_variability": hrv} {
		if _, err := db.pool.Exec(t.Context(), `update metric_points set qty = $2::float8
			where metric_name = $3 and date >= ($1::date - 1)::text || ' 23:00:00 +0000' and date <= $1::text || ' 06:00:00 +0000'`,
			day, v, metric); err != nil {
			t.Fatal(err)
		}
	}
}

func nightRow(date string, hr, hrv *readinessNightChannel, provisional bool) *readinessNightRow {
	return &readinessNightRow{Date: date, HR: hr, HRV: hrv, HRVQuality: "final", WindowHours: 7, Provisional: provisional}
}

// syntheticNights holds one night per date in [from, to] with pulse 50 + (i%3) and HRV 40 + (i%4), one cohort.
func syntheticNights(from string, count int, mutate func(date string, i int, r *readinessNightRow)) *NightSeries {
	n := &NightSeries{From: from, nights: map[string]*readinessNightRow{}}
	for i := 0; i < count; i++ {
		d := subtractDays(from, -i)
		ch := func(v float64) *readinessNightChannel {
			return &readinessNightChannel{Value: v, N: 12, HoursHit: 7, Coverage: 1, Source: "Apple Watch", Epoch: "e1", Method: "sdnn"}
		}
		r := nightRow(d, ch(50+float64(i%3)), ch(40+float64(i%4)), false)
		if mutate != nil {
			mutate(d, i, r)
		}
		n.nights[d] = r
		n.To = d
	}
	return n
}

// Pulse and HRV rows of today, D-1 and D-2 take the same path: the night observation against the baseline
// of that date, one estimator, no daily fallback.
func TestNightChannelRowSamePathForTodayAndPriorDays(t *testing.T) {
	nights := syntheticNights("2026-01-01", 45, nil)
	last := nights.To
	for age := 0; age < 3; age++ {
		d := subtractDays(last, age)
		for _, ch := range []struct{ key, channel string }{{"rhr", health.NightChannelHR}, {"hrv", health.NightChannelHRV}} {
			row := nightChannelRow(nights, d, ch.channel, ch.key, "m", "u")
			bl := nights.Baseline(d, ch.channel)
			obs := nights.Observation(d, ch.channel)
			if !row.ChOK || row.ChReason != nil || row.DailyPresent || row.DailyValue != nil || len(row.DailyVals) != 0 {
				t.Fatalf("%s %s: %+v", ch.key, d, row)
			}
			if row.ChMethod == nil || *row.ChMethod != illnessNightMethod {
				t.Fatalf("%s %s method = %v", ch.key, d, row.ChMethod)
			}
			z := bl.ZToday(health.NightEstimatorMedianMAD)
			if row.ChZ == nil || *row.ChZ != *z || row.ChN != bl.N || row.ChToday != obs.Value || row.ChMedian < 30 || row.ChMedian > 55 {
				t.Fatalf("%s %s: row %+v is not the night baseline %+v", ch.key, d, row, bl)
			}
		}
	}
}

func TestNightChannelRowAbsentNightIsAbsentNotZero(t *testing.T) {
	nights := syntheticNights("2026-01-01", 45, func(d string, i int, r *readinessNightRow) {
		if i == 44 {
			r.HR, r.HRV = nil, nil
		}
	})
	for _, ch := range []string{health.NightChannelHR, health.NightChannelHRV} {
		row := nightChannelRow(nights, nights.To, ch, "k", "m", "u")
		if row.ChOK || row.ChReason == nil || *row.ChReason != health.NightBaselineNoObservation || row.DailyPresent {
			t.Fatalf("%s: %+v", ch, row)
		}
		if *row.ChMethod != illnessNightMethod+":no_observation" {
			t.Fatalf("method %q", *row.ChMethod)
		}
	}
	// No series at all (nil) is the same.
	if row := nightChannelRow(nil, "2026-02-14", health.NightChannelHR, "k", "m", "u"); row.ChOK || row.ChReason == nil {
		t.Fatalf("nil series: %+v", row)
	}
}

func TestNightChannelRowCohortWarmingKeepsReason(t *testing.T) {
	// A cohort change 10 days ago: the baseline nights D-29..D-7 hold only 3 nights of the new cohort.
	nights := syntheticNights("2026-01-01", 45, func(d string, i int, r *readinessNightRow) {
		if i >= 35 {
			r.HR.Epoch, r.HRV.Epoch = "e2", "e2"
		}
	})
	for _, ch := range []string{health.NightChannelHR, health.NightChannelHRV} {
		row := nightChannelRow(nights, nights.To, ch, "k", "m", "u")
		if row.ChOK || row.ChReason == nil || *row.ChReason != health.NightBaselineCohortWarming {
			t.Fatalf("%s: %+v", ch, row)
		}
		if *row.ChMethod != illnessNightMethod+":cohort_warming" {
			t.Fatalf("method %q", *row.ChMethod)
		}
	}
}

// S4-8: a provisional pulse night under 2/3 coverage biases the median upward and may not drive the pulse
// channel or rhr_shift; HRV is not touched by the rule, and a covered provisional night is used normally.
func TestProvisionalLowCoveragePulseNightIsIgnored(t *testing.T) {
	mut := func(cov float64, provisional bool) *NightSeries {
		return syntheticNights("2026-01-01", 45, func(d string, i int, r *readinessNightRow) {
			if i == 44 {
				r.HR.Coverage, r.HRV.Coverage, r.Provisional = cov, cov, provisional
				r.HR.Value += 8 // the short night reads high
			}
		})
	}
	short := mut(0.5, true)
	row := nightChannelRow(short, short.To, health.NightChannelHR, "rhr", "m", "u")
	if row.ChOK || row.ChReason == nil || *row.ChReason != "low_coverage" {
		t.Fatalf("short provisional pulse night used: %+v", row)
	}
	if _, ok, _, _ := nightStressShifts(short, short.To); ok {
		t.Fatal("rhr_shift input available on a short provisional night")
	}
	if hrv := nightChannelRow(short, short.To, health.NightChannelHRV, "hrv", "m", "u"); !hrv.ChOK {
		t.Fatalf("HRV must not be touched by the pulse coverage rule: %+v", hrv)
	}
	if _, _, _, ok := nightStressShifts(short, short.To); !ok {
		t.Fatal("hrv_drop input must stay available")
	}
	for _, c := range []struct {
		name        string
		cov         float64
		provisional bool
	}{{"provisional, covered", 0.8, true}, {"committed, short", 0.5, false}} {
		n := mut(c.cov, c.provisional)
		row := nightChannelRow(n, n.To, health.NightChannelHR, "rhr", "m", "u")
		z, ok, _, _ := nightStressShifts(n, n.To)
		if !row.ChOK || !ok || z < 3 {
			t.Fatalf("%s: row %+v z=%v ok=%v", c.name, row, z, ok)
		}
	}
}

// rhr_shift and hrv_drop: positive pulse z and positive "HRV below baseline" from the same night z_today.
func TestNightStressShiftsAreZToday(t *testing.T) {
	n := syntheticNights("2026-01-01", 45, func(d string, i int, r *readinessNightRow) {
		if i == 44 {
			r.HR.Value += 6
			r.HRV.Value -= 12
		}
	})
	rhr, rhrOK, drop, dropOK := nightStressShifts(n, n.To)
	zr := n.Baseline(n.To, health.NightChannelHR).ZToday(health.NightEstimatorMedianMAD)
	zv := n.Baseline(n.To, health.NightChannelHRV).ZToday(health.NightEstimatorMedianMAD)
	if !rhrOK || !dropOK || rhr != *zr || drop != -*zv || rhr <= 1 || drop <= 1 {
		t.Fatalf("rhr=%v/%v drop=%v/%v zr=%v zv=%v", rhr, rhrOK, drop, dropOK, *zr, *zv)
	}
	// No night: no input, never 0.
	if _, ok, _, ok2 := nightStressShifts(nil, n.To); ok || ok2 {
		t.Fatal("nil series produced shifts")
	}
}

// S4-8: hrv_drop never fires a flag on its own, whatever its size (the shared flag predicates need temp and
// resp, or rhr, next to it), so a limited HRV night (n = 3) cannot raise a flag alone.
func TestHRVDropAloneRaisesNoStressFlag(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	for _, drop := range []float64{1.5, 4, 25} {
		var flags []string
		if err := db.pool.QueryRow(context.Background(), dbtmetrics.BriefingStressSignalsSQL(),
			[]float64{0, 0}, 0.5, nil, nil, drop, nil, nil).Scan(new(*float64), &flags); err != nil {
			t.Fatal(err)
		}
		if len(flags) != 0 {
			t.Fatalf("hrv_drop=%v alone raised %v", drop, flags)
		}
	}
	var flags []string
	if err := db.pool.QueryRow(context.Background(), dbtmetrics.BriefingStressSignalsSQL(),
		[]float64{0, 0}, 0.5, nil, nil, 2.5, 1.0, nil).Scan(new(*float64), &flags); err != nil {
		t.Fatal(err)
	}
	if len(flags) != 1 || flags[0] != "recovery_debt" {
		t.Fatalf("hrv_drop with rhr: %v", flags)
	}
	// Stress formula 3: a drop of 1.5 (a flag under formulas 1 and 2) is below the threshold of 2.0.
	if err := db.pool.QueryRow(context.Background(), dbtmetrics.BriefingStressSignalsSQL(),
		[]float64{0, 0}, 0.5, nil, nil, 1.5, 1.0, nil).Scan(new(*float64), &flags); err != nil {
		t.Fatal(err)
	}
	if len(flags) != 0 {
		t.Fatalf("hrv_drop 1.5 with rhr raised %v under formula 3", flags)
	}
}

// The macro turns the absent night row into a status, not a 0: no_observation is missing, cohort_warming is
// warmup, and the method names the reason.
func TestIllnessChannelMacroNightReasons(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	method := illnessNightMethod
	absent := func(key, reason string) illnessChannelRow {
		m, r := method+":"+reason, reason
		return illnessChannelRow{Day: "2026-02-14", Key: key, Metric: key, Unit: "u", ChPresent: true, ChMethod: &m, ChReason: &r, ChNight: true}
	}
	z := -3.0
	ok := illnessChannelRow{Day: "2026-02-14", Key: "hrv", Metric: "hrv", Unit: "ms", ChPresent: true, ChMethod: &method,
		ChOK: true, ChState: "ready", ChMedian: 40, ChMADSD: 2, ChN: 20, ChToday: 34, ChZ: &z, ChNight: true,
		ChDates: []string{"2026-01-20", "2026-01-31", "2026-02-01", "2026-02-05", "2026-02-07"}}
	// Freshness (illness_channels_v2): a baseline whose nights all lie more than 14 days back is stale.
	stale := ok
	stale.Key, stale.ChDates = "rhr2", []string{"2026-01-16", "2026-01-20", "2026-01-25", "2026-01-28", "2026-01-30"}
	// A daily estimator on the same key would have been preferred or compared before; night rows carry none.
	out, err := db.evaluateIllnessEvidence(t.Context(), "2026-02-14",
		[]illnessChannelRow{absent("rhr", "no_observation"), absent("temp", "cohort_warming"), ok, stale}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.picked["rhr"]; got == nil || got.Status != "missing" || got.Method != method+":no_observation" || got.Value != 0 {
		t.Fatalf("rhr %+v", got)
	}
	if got := out.picked["temp"]; got == nil || got.Status != "warmup" || got.Method != method+":cohort_warming" {
		t.Fatalf("warming %+v", got)
	}
	if got := out.picked["hrv"]; got == nil || got.Status != "ok" || got.Method != method || math.Abs(got.ZScore+3/s5Pred(20)) > 1e-12 || got.Value != 34 || got.Baseline != 40 {
		t.Fatalf("hrv %+v", got)
	}
	if got := out.picked["rhr2"]; got == nil || got.Status != "stale" || got.Method != method+":stale" || got.Value != 34 {
		t.Fatalf("stale baseline %+v", got)
	}
}
