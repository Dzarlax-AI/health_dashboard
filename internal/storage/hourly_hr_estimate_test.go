package storage

import (
	"context"
	"math"
	"sort"
	"testing"
	"time"
)

// Science audit 4.D: the hour heart-rate estimate must not depend on how often
// the watch samples. The physiology below is one deterministic hour: a slow
// drift, symmetric pseudo-random jitter of ±3 bpm and one postural spike
// (+35 bpm for a minute). It is sampled at 1/min and at 1/5min.

func hourFixtureMedian(x []float64) float64 {
	y := append([]float64(nil), x...)
	sort.Float64s(y)
	n := len(y)
	if n%2 == 1 {
		return y[n/2]
	}
	return (y[n/2-1] + y[n/2]) / 2
}

func hourFixtureNoise(sec int) float64 {
	h := uint32(sec) * 2654435761
	h ^= h >> 13
	h *= 0x5bd1e995
	h ^= h >> 15
	return (float64(h%10001)/10000*2 - 1) * 3
}

// hourFixtureHR is the heart rate at `sec` seconds into the hour.
func hourFixtureHR(sec int) float64 {
	v := 62 + 1.5*math.Sin(2*math.Pi*float64(sec)/3600) + hourFixtureNoise(sec)
	if sec >= 23*60 && sec < 24*60 {
		v += 35 // stand-up spike
	}
	return v
}

// hourFixtureSamples returns (second offset, bpm) every stepSec seconds,
// starting 30 s into each 5-minute bucket. burst adds, in the third minute of
// every bucket, a dense burst: 10 extra samples 25 bpm above the physiology
// (the watch samples densely during a brief exertion).
func hourFixtureSamples(stepSec int, burst bool) (secs []int, bpm []float64) {
	for b := 0; b < 12; b++ {
		for s := b*300 + 30; s < (b+1)*300; s += stepSec {
			secs, bpm = append(secs, s), append(bpm, hourFixtureHR(s))
		}
		if burst {
			for j := 0; j < 10; j++ {
				s := b*300 + 121 + 5*j
				secs, bpm = append(secs, s), append(bpm, hourFixtureHR(s)+25)
			}
		}
	}
	return secs, bpm
}

type hourEstimator int

const (
	hourEstimateMinuteCells   hourEstimator = iota // current: minute medians → bucket median → hour median
	hourEstimateSampleMedians                      // bucket median over raw samples (no minute cells)
	hourEstimateMinima                             // pre-4.D: median of 5-minute minima
)

// hourEstimate is the Go reference of hourlyHRSeriesSQL (hourEstimateMinuteCells)
// and of the two estimators it replaced.
func hourEstimate(secs []int, bpm []float64, kind hourEstimator) float64 {
	buckets := map[int][]float64{}
	if kind == hourEstimateMinuteCells {
		minutes := map[int][]float64{}
		for i, s := range secs {
			minutes[s/60] = append(minutes[s/60], bpm[i])
		}
		for m, xs := range minutes {
			buckets[m/5] = append(buckets[m/5], hourFixtureMedian(xs))
		}
	} else {
		for i, s := range secs {
			buckets[s/300] = append(buckets[s/300], bpm[i])
		}
	}
	var values []float64
	for _, xs := range buckets {
		if kind == hourEstimateMinima {
			m := xs[0]
			for _, x := range xs {
				m = math.Min(m, x)
			}
			values = append(values, m)
		} else {
			values = append(values, hourFixtureMedian(xs))
		}
	}
	return hourFixtureMedian(values)
}

func TestHourEstimateSamplingRateIndependent(t *testing.T) {
	denseS, denseV := hourFixtureSamples(60, false)
	sparseS, sparseV := hourFixtureSamples(300, false)
	dense, sparse := hourEstimate(denseS, denseV, hourEstimateMinuteCells), hourEstimate(sparseS, sparseV, hourEstimateMinuteCells)
	if d := math.Abs(dense - sparse); d >= 1 {
		t.Fatalf("bucket-median hour estimate depends on the sampling rate: 1/min %.2f vs 1/5min %.2f (|Δ| %.2f ≥ 1)", dense, sparse, d)
	}
	// The test bites: the old 5-minute-minimum estimate falls as the rate rises.
	oldDense, oldSparse := hourEstimate(denseS, denseV, hourEstimateMinima), hourEstimate(sparseS, sparseV, hourEstimateMinima)
	if d := oldSparse - oldDense; d <= 1 {
		t.Fatalf("old minimum estimate should differ by > 1 bpm between rates, got 1/min %.2f vs 1/5min %.2f", oldDense, oldSparse)
	}
	// The spike does not move the estimate off the resting level.
	if math.Abs(dense-62) > 2 {
		t.Fatalf("hour estimate %.2f is not near the resting level", dense)
	}
	// A dense burst (one minute of every bucket sampled 10x, elevated) counts as
	// one minute: the estimate stays within 1 bpm of the uniform 1/min one.
	burstS, burstV := hourFixtureSamples(60, true)
	if b := hourEstimate(burstS, burstV, hourEstimateMinuteCells); math.Abs(b-dense) >= 1 {
		t.Fatalf("burst moves the minute-cell estimate: %.2f vs uniform %.2f", b, dense)
	}
	// The test bites: bucket medians over raw samples follow the burst.
	if b := hourEstimate(burstS, burstV, hourEstimateSampleMedians); b-hourEstimate(denseS, denseV, hourEstimateSampleMedians) <= 1 {
		t.Fatalf("sample-median estimate should follow the burst by > 1 bpm, got %.2f", b)
	}
}

// TestHourlyHRSeriesSQLMatchesReference runs the production estimator SQL on
// the same hour sampled at both rates.
func TestHourlyHRSeriesSQLMatchesReference(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	loc := time.UTC
	receipt := insertTestRawRecord(t, db, "hour-estimate-fixture")
	type fixtureHour struct {
		step  int
		burst bool
	}
	hours := map[fixtureHour]time.Time{
		{60, false}:  time.Date(2024, 3, 4, 10, 0, 0, 0, loc),
		{300, false}: time.Date(2024, 3, 5, 10, 0, 0, 0, loc),
		{60, true}:   time.Date(2024, 3, 6, 10, 0, 0, 0, loc),
	}
	for h, start := range hours {
		secs, bpm := hourFixtureSamples(h.step, h.burst)
		var dates []string
		for _, s := range secs {
			dates = append(dates, start.Add(time.Duration(s)*time.Second).Format(baselineFixtureLayout))
		}
		if _, err := db.pool.Exec(ctx, `
			INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality)
			SELECT $1, 'heart_rate', 'count/min', d, q, 'Apple Watch', 'ok'
			  FROM unnest($2::text[], $3::float8[]) AS u(d, q)`, receipt, dates, bpm); err != nil {
			t.Fatal(err)
		}
	}
	got := map[fixtureHour]float64{}
	for h, start := range hours {
		var hour time.Time
		var value float64
		var buckets, samples int
		if err := db.pool.QueryRow(ctx, hourlyHRSeriesSQL,
			start.Format(baselineFixtureLayout), start.Add(time.Hour).Format(baselineFixtureLayout),
		).Scan(&hour, &value, &buckets, &samples); err != nil {
			t.Fatal(err)
		}
		secs, bpm := hourFixtureSamples(h.step, h.burst)
		// metric_points.qty is REAL: compare with a single-precision tolerance.
		if want := hourEstimate(secs, bpm, hourEstimateMinuteCells); math.Abs(value-want) > 1e-3 {
			t.Fatalf("%+v: SQL hour estimate %.4f, reference %.4f", h, value, want)
		}
		if buckets != 12 || samples != len(secs) {
			t.Fatalf("%+v: buckets %d samples %d, want 12 and %d", h, buckets, samples, len(secs))
		}
		got[h] = value
	}
	uniform := got[fixtureHour{60, false}]
	if d := math.Abs(uniform - got[fixtureHour{300, false}]); d >= 1 {
		t.Fatalf("SQL hour estimate depends on the sampling rate: |Δ| %.2f", d)
	}
	if d := math.Abs(uniform - got[fixtureHour{60, true}]); d >= 1 {
		t.Fatalf("SQL hour estimate follows a dense burst: |Δ| %.2f", d)
	}
}
