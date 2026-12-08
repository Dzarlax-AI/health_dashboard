package storage

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"testing"
)

// suspectHourly returns `days` days of readings from fixture day `first`,
// one per listed local hour, with qty from gen(day, hour).
func suspectHourly(metric, units, source string, first, days int, hours []int, gen func(d, h int) float64) []MetricPoint {
	var points []MetricPoint
	for d := first; d < first+days; d++ {
		for _, h := range hours {
			points = append(points, MetricPoint{MetricName: metric, Units: units, Source: source,
				Date: fmt.Sprintf("%s %02d:%02d:00 +0100", suspectFixtureDay(d), h, (d*7+h)%60), Qty: gen(d, h)})
		}
	}
	return points
}

// quarter rounds to 0.25 so the value is exact in the REAL qty column.
func quarter(v float64) float64 { return math.Round(v*4) / 4 }

func allHours() []int {
	h := make([]int, 24)
	for i := range h {
		h[i] = i
	}
	return h
}

type suspectCase struct {
	name, metric, units, clock string
	qty                        float64
	want                       string
}

// Ordinary readings that the former mean/SD rule flagged stay ok; readings
// implausible for the person and source are flagged. Each case is checked
// against the Go twin first, so the fixture documents why.
func TestSuspectRobustRuleOrdinaryVersusArtefacts(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const watch = "Apple Watch"
	rng := rand.New(rand.NewSource(7))
	night := func(h int) bool { return h < 8 }
	// HRV: day readings around 32 ms, night readings higher and wider, as in
	// real data (night median ~45, p95 ~110).
	hrv := func(_, h int) float64 {
		if night(h) {
			return quarter(45 * math.Exp(0.45*rng.NormFloat64()))
		}
		return quarter(32 * math.Exp(0.3*rng.NormFloat64()))
	}
	// SpO2: integer readings 94–98.
	spo2 := func(_, _ int) float64 { return float64(94 + rng.Intn(5)) }
	// Respiratory rate: a tight baseline 15–16 /min in half steps.
	rr := func(_, _ int) float64 { return 15 + 0.5*float64(rng.Intn(3)) }
	// Resting HR: one value a day, 55–65.
	rhr := func(d, _ int) float64 { return float64(55 + (d*7)%11) }

	var points []MetricPoint
	points = append(points, suspectHourly("heart_rate_variability", "ms", watch, 0, 30, allHours(), hrv)...)
	points = append(points, suspectHourly("blood_oxygen_saturation", "%", watch, 0, 30, []int{0, 1, 2, 3, 4, 5, 6, 10, 14, 18, 22}, spo2)...)
	points = append(points, suspectHourly("respiratory_rate", "count/min", watch, 0, 30, []int{0, 1, 2, 3, 4, 5, 6}, rr)...)
	points = append(points, suspectHourly("resting_heart_rate", "count/min", watch, 0, 30, []int{23}, rhr)...)

	day := suspectFixtureDay(30)
	cases := []suspectCase{
		{"night HRV 144 ms", "heart_rate_variability", "ms", "02:01:00", 144, "ok"},
		{"night HRV 175 ms", "heart_rate_variability", "ms", "07:15:00", 175, "ok"},
		{"day HRV 66 ms", "heart_rate_variability", "ms", "13:00:00", 66, "ok"},
		{"HRV artefact 290 ms", "heart_rate_variability", "ms", "03:30:00", 290, "suspect"},
		{"resting HR 69", "resting_heart_rate", "count/min", "23:05:00", 69, "ok"},
		{"SpO2 89 %", "blood_oxygen_saturation", "%", "03:10:00", 89, "ok"},
		{"SpO2 80 % desaturation", "blood_oxygen_saturation", "%", "05:10:00", 80, "ok"},
		{"SpO2 72 %", "blood_oxygen_saturation", "%", "04:10:00", 72, "suspect"},
		{"respiratory rate 17", "respiratory_rate", "count/min", "02:20:00", 17, "ok"},
		{"respiratory rate 21 illness rise", "respiratory_rate", "count/min", "05:20:00", 21, "ok"},
		{"resting HR 80 illness rise", "resting_heart_rate", "count/min", "23:15:00", 80, "ok"},
		{"respiratory rate 40", "respiratory_rate", "count/min", "04:20:00", 40, "suspect"},
	}
	baseline := map[string][]float64{}
	for _, p := range points {
		baseline[p.MetricName] = append(baseline[p.MetricName], p.Qty)
	}
	formerFlagged := 0
	for _, c := range cases {
		z := suspectRobustZ(baseline[c.metric], c.qty, suspectScaleFloor[c.metric])
		if (z > SuspectSigma) != (c.want == "suspect") {
			t.Fatalf("fixture: %s has robust z %.2f, want %s at %.0f", c.name, z, c.want, SuspectSigma)
		}
		mean, sd := meanSD(baseline[c.metric])
		if c.want == "ok" && math.Abs(c.qty-mean)/sd > formerSuspectSigma {
			formerFlagged++
		}
		points = append(points, MetricPoint{MetricName: c.metric, Units: c.units, Source: watch, Date: day + " " + c.clock + " +0100", Qty: c.qty})
	}
	// The fixture is meaningful only if the former rule flagged most of the
	// ordinary readings.
	if formerFlagged < 4 {
		t.Fatalf("former rule flags only %d ordinary readings; fixture too easy", formerFlagged)
	}
	insertSuspectFixture(t, db, points)

	if _, err := db.MarkSuspectPointsAsOf(day, SuspectSweepDays, SuspectSigma); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if q := suspectQuality(t, db, c.metric, day+" "+c.clock+" +0100", watch); q != c.want {
			t.Errorf("%s = %q, want %q", c.name, q, c.want)
		}
	}
	var bad int
	if err := db.pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM metric_points WHERE quality<>'ok'`).Scan(&bad); err != nil {
		t.Fatal(err)
	}
	if bad != 3 {
		t.Fatalf("%d points flagged, want only the three artefacts", bad)
	}
}

// suspectOraclePoint is a stored point as the Go twin replays it.
type suspectOraclePoint struct {
	id          int64
	day, source string
	qty         float64
}

// suspectOracleReplay replays the rule in Go: dates ascending per source,
// baseline = ok points of the source on the 30 dates before, >= 7 dates,
// flagged points leave later baselines. It returns the flagged ids.
func suspectOracleReplay(points []suspectOraclePoint, floor, sigma float64) (flagged []int64, nearThreshold int) {
	bySource := map[string]map[string][]suspectOraclePoint{}
	for _, p := range points {
		if bySource[p.source] == nil {
			bySource[p.source] = map[string][]suspectOraclePoint{}
		}
		bySource[p.source][p.day] = append(bySource[p.source][p.day], p)
	}
	for _, days := range bySource {
		var order []string
		for d := range days {
			order = append(order, d)
		}
		slices.Sort(order)
		ok := map[string][]float64{}
		for _, day := range order {
			from, _ := suspectBaselineFrom(day)
			var base []float64
			dates := 0
			for d, vals := range ok {
				if d >= from && d < day && len(vals) > 0 {
					base = append(base, vals...)
					dates++
				}
			}
			for _, p := range days[day] {
				if dates >= SuspectMinBaselineDates {
					z := suspectRobustZ(base, p.qty, floor)
					if math.Abs(z-sigma) < 1e-6 {
						nearThreshold++
					}
					if z > sigma {
						flagged = append(flagged, p.id)
						continue
					}
				}
				ok[day] = append(ok[day], p.qty)
			}
		}
	}
	slices.Sort(flagged)
	return flagged, nearThreshold
}

// The SQL rule and its Go twin flag exactly the same points on a randomised
// two-source fixture with artefacts, gaps (a source with too few baseline
// dates) and flags that leave later baselines.
func TestSuspectRuleMatchesGoTwin(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const metric = "heart_rate_variability"
	rng := rand.New(rand.NewSource(20261209))
	var points []MetricPoint
	const days = 75
	for d := 0; d < days; d++ {
		for si, source := range []string{"Apple Watch", "RingConn", "Sparse Strap"} {
			if si == 2 && d%5 != 0 {
				continue // a source with few dates
			}
			n := 4 + rng.Intn(10)
			for i := 0; i < n; i++ {
				qty := (35 + 15*float64(si)) * math.Exp(0.25*rng.NormFloat64())
				switch r := rng.Float64(); {
				case r < 0.02:
					qty *= 2.5 + 3*rng.Float64()
				case r < 0.03:
					qty *= 0.15 + 0.2*rng.Float64()
				}
				qty = math.Min(math.Max(quarter(qty), 4.25), 299.75)
				points = append(points, MetricPoint{MetricName: metric, Units: "ms", Source: source, Qty: qty,
					Date: fmt.Sprintf("%s %02d:%02d:%02d +0100", suspectFixtureDay(d), i, rng.Intn(60), si)})
			}
		}
	}
	insertSuspectFixture(t, db, points)
	if _, err := db.ReplaySuspectPoints(suspectFixtureDay(0), suspectFixtureDay(days-1), SuspectSigma); err != nil {
		t.Fatal(err)
	}

	rows, err := db.pool.Query(ctx, `SELECT id, SUBSTRING(date,1,10), source, qty FROM metric_points WHERE metric_name=$1`, metric)
	if err != nil {
		t.Fatal(err)
	}
	var stored []suspectOraclePoint
	for rows.Next() {
		var p suspectOraclePoint
		if err := rows.Scan(&p.id, &p.day, &p.source, &p.qty); err != nil {
			t.Fatal(err)
		}
		stored = append(stored, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(stored, func(a, b suspectOraclePoint) int { return int(a.id - b.id) })
	want, near := suspectOracleReplay(stored, suspectScaleFloor[metric], SuspectSigma)
	if near != 0 {
		t.Fatalf("%d points sit within 1e-6 of the threshold; change the seed", near)
	}
	if len(want) < 10 {
		t.Fatalf("twin flags only %d points; fixture must exercise the rule", len(want))
	}
	if got := suspectIDs(t, db); !slices.Equal(got, want) {
		t.Fatalf("SQL flagged %d points %v, Go twin %d points %v", len(got), got, len(want), want)
	}
}

// A date whose only readings are non-positive is not a baseline date, and a
// NULL source keeps its own baseline apart from the empty-string source.
func TestSuspectBaselineEdgeCasesNonPositiveDatesAndNullSource(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const metric = "heart_rate_variability"
	var points []MetricPoint
	add := func(source string, day int, qty float64) {
		points = append(points, MetricPoint{MetricName: metric, Units: "ms", Source: source, Qty: qty,
			Date: fmt.Sprintf("%s 03:00:00 +0100", suspectFixtureDay(day))})
	}
	// Source A: six positive baseline dates and a seventh date with only a zero.
	for d := 0; d < 6; d++ {
		add("A", d, 50+float64(d))
	}
	add("A", 6, 0)
	add("A", 7, 500)
	// Source B: the control, seven positive baseline dates.
	for d := 0; d < 7; d++ {
		add("B", d, 50+float64(d))
	}
	add("B", 7, 500)
	// Empty-string source around 30 ms, the future NULL source around 100 ms.
	for d := 0; d < 10; d++ {
		add("", d, 30)
		add("to-null", d, 100)
	}
	add("", 10, 100)
	add("to-null", 10, 100)
	add("to-null", 11, 400)
	insertSuspectFixture(t, db, points)
	if _, err := db.pool.Exec(ctx, `UPDATE metric_points SET source=NULL WHERE source='to-null'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReplaySuspectPoints(suspectFixtureDay(0), suspectFixtureDay(11), SuspectSigma); err != nil {
		t.Fatal(err)
	}
	rows, err := db.pool.Query(ctx, `SELECT COALESCE(source,'<null>'), SUBSTRING(date,1,10), qty FROM metric_points
		 WHERE metric_name=$1 AND quality='suspect' ORDER BY 1, 2`, metric)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var source, day string
		var qty float64
		if err := rows.Scan(&source, &day, &qty); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %s %g", source, day, qty))
	}
	rows.Close()
	want := []string{
		fmt.Sprintf(" %s 100", suspectFixtureDay(10)),
		fmt.Sprintf("<null> %s 400", suspectFixtureDay(11)),
		fmt.Sprintf("B %s 500", suspectFixtureDay(7)),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("suspect points = %q, want %q (A has six positive baseline dates; NULL source is its own baseline)", got, want)
	}
}

// Every swept metric has a scale floor, and no retired metric is swept.
func TestSuspectEligibleMetricsHaveFloorsAndNoneIsRetired(t *testing.T) {
	for metric := range zScoreEligible {
		if f, ok := suspectScaleFloor[metric]; !ok || !(f > 0) {
			t.Errorf("%s is swept without a positive scale floor", metric)
		}
		if retiredSuspectMetrics[metric] {
			t.Errorf("%s is both swept and retired", metric)
		}
	}
	for metric := range suspectScaleFloor {
		if !zScoreEligible[metric] {
			t.Errorf("%s has a floor but is not swept", metric)
		}
	}
}
