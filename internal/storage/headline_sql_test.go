package storage

import (
	"context"
	"encoding/json"
	"health-receiver/internal/testdb"
	"math"
	"testing"
	"time"

	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5/pgxpool"
)

// macroParityPool opens the disposable test PostgreSQL the same way as every
// other DB test (testdb.DSN: READINESS_TEST_DSN, else the libpq PG*
// variables CI sets), so the parity tests run in CI instead of skipping.
// They only run SELECTs over inline inputs, so no schema is needed.
func macroParityPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := testdb.DSN(t)
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

const parityEps = 1e-9

func closeEnough(a, b float64) bool {
	return math.Abs(a-b) <= parityEps*math.Max(1, math.Max(math.Abs(a), math.Abs(b)))
}

// headlineFixture is a newest-first calendar series per metric; 0 = no data.
type headlineFixture struct {
	name            string
	rhr, hrv, sleep []float64
	awake           float64 // LastDate night awake hours; <0 = unknown
	legacy          bool    // undated legacy slices instead of Daily rows
}

func ptrOf(v float64) *float64 {
	if v <= 0 {
		return nil
	}
	return &v
}

func (f headlineFixture) raw() health.RawMetrics {
	const n = 30
	last := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC) // window crosses the Oct 25 DST change
	at := func(s []float64, i int) float64 {
		if i < len(s) {
			return s[i]
		}
		return 0
	}
	d := health.RawMetrics{LastDate: last.Format(time.DateOnly)}
	if f.legacy {
		d.RHR, d.HRV, d.Sleep = f.rhr, f.hrv, f.sleep
		if f.awake >= 0 {
			d.Awake = []float64{f.awake}
		}
		return d
	}
	for i := 0; i < n; i++ {
		row := health.DailyHealthMetrics{Date: last.AddDate(0, 0, -i).Format(time.DateOnly),
			RHR: ptrOf(at(f.rhr, i)), HRV: ptrOf(at(f.hrv, i)), Sleep: ptrOf(at(f.sleep, i))}
		if i == 0 && f.awake >= 0 {
			a := f.awake
			row.Awake = &a
		}
		d.Daily = append(d.Daily, row)
	}
	return d
}

// alt repeats a, b, a, b ... for n days: the mean is (a+b)/2 and the population SD |a-b|/2.
func alt(a, b float64, from, to int) []float64 {
	out := make([]float64, to)
	for i := from; i < to; i++ {
		if (i-from)%2 == 0 {
			out[i] = a
		} else {
			out[i] = b
		}
	}
	return out
}

// base builds a 13-day series (days 1-12 filled, 7..12 are the baseline) with
// the given today value: present = 13, baseline = 6 values.
func base(today, a, b float64) []float64 {
	s := alt(a, b, 1, 13)
	s[0] = today
	return s
}

func TestHeadlineMacroExplainsSteps(t *testing.T) {
	db := &DB{pool: macroParityPool(t)}
	// Defaults: HRV 50/60 (mean 55, SD 5), RHR 58/62 (mean 60, SD 2), sleep 7/8 (mean 7.5, SD 0.5).
	f := headlineFixture{name: "stable", hrv: base(62.5, 50, 60), rhr: base(60, 58, 62), sleep: base(7.5, 7, 8), awake: 0.2}
	v, err := headlineVerdictSQL(context.Background(), db.pool, health.HeadlineSeriesInputs(f.raw()))
	if err != nil {
		t.Fatal(err)
	}
	var steps struct {
		Deviation struct {
			Selected   string `json:"selected"`
			Candidates []struct {
				Metric      string  `json:"metric"`
				ZScore      float64 `json:"z_score"`
				Baseline    float64 `json:"baseline"`
				MinAbs      float64 `json:"min_abs"`
				Plausible   bool    `json:"plausible"`
				Meaningful  bool    `json:"meaningful"`
				MaxVsUsual  float64 `json:"max_pct_vs_usual"`
				MaxDayOnDay float64 `json:"max_pct_day_over_day"`
			} `json:"candidates"`
		} `json:"deviation"`
		Thresholds map[string]float64 `json:"thresholds"`
	}
	if err := json.Unmarshal(v.Steps, &steps); err != nil {
		t.Fatal(err)
	}
	if v.Key != "single_deviation" || steps.Deviation.Selected != "heart_rate_variability" || len(steps.Deviation.Candidates) != 3 {
		t.Fatalf("unexpected explanation: %s", v.Steps)
	}
	hrv := steps.Deviation.Candidates[0]
	if !closeEnough(hrv.ZScore, 1.5) || !closeEnough(hrv.Baseline, 55) || hrv.MinAbs != 5 || !hrv.Plausible || !hrv.Meaningful || hrv.MaxVsUsual != 60 || hrv.MaxDayOnDay != 70 {
		t.Fatalf("hrv candidate step: %+v", hrv)
	}
	if steps.Thresholds["warning_abs_z"] != 1.5 || steps.Thresholds["stress_signals_required"] != 2 {
		t.Fatalf("thresholds: %v", steps.Thresholds)
	}
}
