package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"testing"
	"time"

	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5/pgxpool"
)

// macroParityPool opens the disposable PostgreSQL named by
// READINESS_TEST_DSN. The macro parity tests only run SELECTs over inline
// inputs, so no schema is needed.
func macroParityPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("READINESS_TEST_DSN")
	if os.Getenv("HEALTH_DB_TESTS") != "1" || dsn == "" {
		t.Skip("set HEALTH_DB_TESTS=1 and READINESS_TEST_DSN for macro parity tests")
	}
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

func sameDeltas(a, b []health.HeadlineMetricDelta) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.Metric != y.Metric || x.Unit != y.Unit || !closeEnough(x.Value, y.Value) ||
			!closeEnough(x.Baseline, y.Baseline) || !closeEnough(x.DeltaAbs, y.DeltaAbs) ||
			!closeEnough(x.DeltaPct, y.DeltaPct) || !closeEnough(x.ZScore, y.ZScore) {
			return false
		}
	}
	return true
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

func headlineFixtures() []headlineFixture {
	// Defaults: HRV 50/60 (mean 55, SD 5), RHR 58/62 (mean 60, SD 2), sleep 7/8 (mean 7.5, SD 0.5).
	hrv := func(today float64) []float64 { return base(today, 50, 60) }
	rhr := func(today float64) []float64 { return base(today, 58, 62) }
	slp := func(today float64) []float64 { return base(today, 7, 8) }
	fx := []headlineFixture{
		{name: "stable", hrv: hrv(55), rhr: rhr(60), sleep: slp(7.5), awake: 0.2},
		{name: "empty history", awake: -1},
		{name: "today missing everywhere", hrv: hrv(0), rhr: rhr(0), sleep: slp(0), awake: -1},
		{name: "only nine present", hrv: append(append([]float64{60}, make([]float64, 0)...), alt(50, 60, 1, 6)...), awake: -1},
		{name: "eight present", hrv: alt(50, 60, 0, 8), awake: -1},
		{name: "nine present exactly", hrv: append([]float64{61}, append(alt(50, 60, 1, 7), 50, 60)...), awake: -1},
		{name: "today missing hrv only", hrv: hrv(0), rhr: rhr(60), sleep: slp(7.5), awake: 0.2},
		{name: "sleep debt only", hrv: hrv(55), rhr: rhr(60), sleep: slp(6.0), awake: 0.2},
		{name: "sleep debt boundary 6.5 not debt", hrv: hrv(55), rhr: rhr(60), sleep: slp(6.5), awake: 0.2},
		{name: "sleep debt just under 6.5", hrv: hrv(55), rhr: rhr(60), sleep: slp(6.49), awake: 0.2},
		{name: "sleep debt without history", sleep: []float64{5.5}, awake: 0.1},
		{name: "sleep debt thin history", sleep: append([]float64{5.5}, alt(7, 8, 1, 8)...), awake: -1},
		{name: "awake exactly 0.5 does not fire", hrv: hrv(55), rhr: rhr(60), sleep: slp(6.0), awake: 0.5},
		{name: "awake alone", hrv: hrv(55), rhr: rhr(60), sleep: slp(7.5), awake: 0.9},
		{name: "hrv z exactly -1 plus awake", hrv: hrv(50), rhr: rhr(60), sleep: slp(7.5), awake: 0.8},
		{name: "hrv z just above -1 plus awake", hrv: hrv(50.01), rhr: rhr(60), sleep: slp(7.5), awake: 0.8},
		{name: "rhr delta 5 plus sleep", hrv: hrv(55), rhr: base(65, 58, 62), sleep: slp(6), awake: 0.1},
		{name: "rhr delta just under 5", hrv: hrv(55), rhr: base(64.99, 58, 62), sleep: slp(7.5), awake: 0.1},
		// z exactly 1.0 / 1.5 on HRV (mean 55, SD 5), no other markers.
		{name: "hrv z 1.0 positive", hrv: hrv(60), rhr: rhr(60), sleep: slp(7.5), awake: 0.1},
		{name: "hrv z 1.5 positive", hrv: hrv(62.5), rhr: rhr(60), sleep: slp(7.5), awake: 0.1},
		{name: "hrv z just under 1.0", hrv: hrv(59.99), rhr: rhr(60), sleep: slp(7.5), awake: 0.1},
		{name: "hrv low warning single", hrv: hrv(47.5), rhr: rhr(60), sleep: slp(7.5), awake: 0.1},
		{name: "hrv low info single", hrv: hrv(49), rhr: rhr(60), sleep: slp(7.5), awake: 0.1},
		{name: "rhr up warning single", hrv: hrv(55), rhr: rhr(64), sleep: slp(7.5), awake: 0.1},
		{name: "rhr up z 1.5 warning boundary", hrv: hrv(55), rhr: rhr(63), sleep: slp(7.5), awake: 0.1},
		{name: "rhr up info single", hrv: hrv(55), rhr: rhr(62.9), sleep: slp(7.5), awake: 0.1},
		{name: "rhr down positive", hrv: hrv(55), rhr: rhr(56), sleep: slp(7.5), awake: 0.1},
		{name: "rhr down positive just 3 bpm", hrv: hrv(55), rhr: rhr(57), sleep: slp(7.5), awake: 0.1},
		{name: "sleep up positive", hrv: hrv(55), rhr: rhr(60), sleep: slp(8.5), awake: 0.1},
		{name: "sleep down info not debt", hrv: hrv(55), rhr: rhr(60), sleep: slp(6.8), awake: 0.1},
		{name: "sleep up under floor", hrv: hrv(55), rhr: rhr(60), sleep: base(7.7, 7.45, 7.55), awake: 0.1},
		{name: "hrv below floor", hrv: base(58, 54, 56), rhr: rhr(60), sleep: slp(7.5), awake: 0.1},
		{name: "rhr below floor", hrv: hrv(55), rhr: base(62, 59.5, 60.5), sleep: slp(7.5), awake: 0.1},
		{name: "rhr flat usual plausible-less drop", hrv: hrv(55), rhr: base(44, 60, 60), sleep: slp(7.5), awake: 0.1},
		{name: "rhr drop over 15 pct only", hrv: hrv(55), rhr: rhr(49), sleep: slp(7.5), awake: 0.1},
		{name: "rhr rise day over day over 15 pct", hrv: hrv(55), rhr: rhr(68.9), sleep: slp(7.5), awake: 0.1},
		{name: "rhr rise over 15 pct vs usual", hrv: hrv(55), rhr: append([]float64{69.5}, alt(58, 62, 2, 13)[1:]...), sleep: slp(7.5), awake: 0.1},
		{name: "hrv day over day too large", hrv: append([]float64{61, 30}, alt(50, 60, 2, 13)[2:]...), rhr: rhr(60), sleep: slp(7.5), awake: 0.1},
		{name: "hrv pct vs usual too large", hrv: base(100, 50, 60), rhr: rhr(60), sleep: slp(7.5), awake: 0.1},
		{name: "sleep implausibly long", hrv: hrv(55), rhr: rhr(60), sleep: slp(15.5), awake: 0.1},
		{name: "sleep under a third of usual", hrv: hrv(55), rhr: rhr(60), sleep: base(7, 22, 24), awake: 0.1},
		{name: "implausible plus valid candidate", hrv: hrv(62.5), rhr: base(44, 60, 60), sleep: slp(7.5), awake: 0.1},
		{name: "tie hrv first", hrv: hrv(65), rhr: rhr(64), sleep: slp(7.5), awake: 0.1},
		{name: "rhr bigger than hrv", hrv: hrv(61), rhr: rhr(63.5), sleep: slp(7.5), awake: 0.1},
		{name: "flat baselines zero sd", hrv: base(55, 55, 55), rhr: base(60, 60, 60), sleep: base(7.5, 7.5, 7.5), awake: 0.1},
		{name: "legacy slices stable", legacy: true, hrv: hrv(55), rhr: rhr(60), sleep: slp(7.5), awake: 0.2},
		{name: "legacy slices stress", legacy: true, hrv: hrv(50), rhr: rhr(66), sleep: slp(7.5), awake: 0.1},
		{name: "legacy empty", legacy: true, awake: -1},
	}
	// Every 2-of-4 stress combination plus triples and all four.
	for mask := 3; mask < 16; mask++ {
		bits := 0
		for b := 0; b < 4; b++ {
			bits += (mask >> b) & 1
		}
		if bits < 2 {
			continue
		}
		f := headlineFixture{name: fmt.Sprintf("stress mask %04b", mask), hrv: hrv(55), rhr: rhr(60), sleep: slp(7.5), awake: 0.1}
		if mask&1 != 0 {
			f.rhr = rhr(66)
		}
		if mask&2 != 0 {
			f.sleep = slp(6.0)
		}
		if mask&4 != 0 {
			f.hrv = hrv(45)
		}
		if mask&8 != 0 {
			f.awake = 0.75
		}
		fx = append(fx, f)
	}
	// Single markers for each of the four, to prove one alone is not stress.
	for b, name := range []string{"rhr", "sleep", "hrv", "awake"} {
		f := headlineFixture{name: "single marker " + name, hrv: hrv(55), rhr: rhr(60), sleep: slp(7.5), awake: 0.1}
		switch b {
		case 0:
			f.rhr = rhr(66)
		case 1:
			f.sleep = slp(6.0)
		case 2:
			f.hrv = hrv(45)
		case 3:
			f.awake = 0.75
		}
		fx = append(fx, f)
	}
	return fx
}

func checkHeadlineParity(t *testing.T, db *DB, name string, d health.RawMetrics, seen map[string]int) {
	t.Helper()
	ctx := context.Background()
	for _, lang := range []string{"en", "ru"} {
		ls := health.GetStrings(lang)
		want := health.ComputeHeadline(d, ls)
		got, err := db.headlineSQL(ctx, d, ls)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if (want == nil) != (got == nil) {
			t.Fatalf("%s/%s: nil mismatch: go=%+v sql=%+v", name, lang, want, got)
		}
		if want == nil {
			seen["nil"]++
			continue
		}
		if want.Key != got.Key || want.Severity != got.Severity || want.Title != got.Title || want.Detail != got.Detail ||
			!sameDeltas(want.Metrics, got.Metrics) || (want.Metrics == nil) != (got.Metrics == nil) {
			t.Fatalf("%s/%s: headline differs\n go:  %+v\n sql: %+v", name, lang, want, got)
		}
		seen[want.Key+"/"+want.Severity]++
	}
}

func TestHeadlineMacroMatchesGo(t *testing.T) {
	db := &DB{pool: macroParityPool(t)}
	seen := map[string]int{}
	for _, f := range headlineFixtures() {
		checkHeadlineParity(t, db, f.name, f.raw(), seen)
	}
	for _, want := range []string{"nil", "stress/warning", "sleep_debt/warning", "stable/info", "single_deviation/info",
		"single_deviation/warning", "single_deviation/positive"} {
		if seen[want] == 0 {
			t.Errorf("no fixture produced %s: %v", want, seen)
		}
	}
	t.Logf("outcomes: %v", seen)
}

// The fuzz draws values from coarse grids so thresholds (|z| 1.0 and 1.5, 5 bpm,
// 6.5 h, 0.5 h, bounds) are hit exactly as well as crossed.
func TestHeadlineMacroMatchesGoRandomized(t *testing.T) {
	db := &DB{pool: macroParityPool(t)}
	rng := rand.New(rand.NewSource(20261207))
	pick := func(vals ...float64) float64 { return vals[rng.Intn(len(vals))] }
	series := func(centre, step float64, grid int) []float64 {
		out := make([]float64, 30)
		days := 4 + rng.Intn(27)
		for i := 0; i < days; i++ {
			if rng.Intn(6) == 0 {
				continue
			}
			out[i] = centre + step*float64(rng.Intn(grid)-grid/2)
		}
		return out
	}
	seen := map[string]int{}
	for i := 0; i < 600; i++ {
		f := headlineFixture{
			hrv: series(55, 2.5, 7), rhr: series(60, 1, 9), sleep: series(7.5, 0.25, 9),
			awake: pick(-1, 0, 0.25, 0.5, 0.5001, 0.75, 1.2),
		}
		if rng.Intn(8) == 0 {
			f.legacy = true
		}
		checkHeadlineParity(t, db, fmt.Sprintf("random %d", i), f.raw(), seen)
	}
	t.Logf("outcomes: %v", seen)
}

func TestHeadlineMacroExplainsSteps(t *testing.T) {
	db := &DB{pool: macroParityPool(t)}
	f := headlineFixtures()[0]
	f.hrv = base(62.5, 50, 60)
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
