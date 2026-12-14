package storage

// Parity for the MCP analytics macros (experiments/dbt_metrics/macros/mcp_*.sql).
// The oracle functions below are the Go arithmetic the MCP tools used before
// dbt took it over. Each case must produce byte-identical JSON from both paths.
// Opt-in: HEALTH_DB_TESTS=1 and READINESS_TEST_DSN (or libpq env vars).

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"testing"
	"time"

	"health-receiver/internal/testdb"
)

func mcpAnalyticsDB(t *testing.T) *DB {
	t.Helper()
	dsn := testdb.DSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return &DB{pool: pool}
}

func mcpMustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func mcpDaily(start time.Time, values ...float64) []DataPoint {
	out := make([]DataPoint, 0, len(values))
	for i, v := range values {
		out = append(out, DataPoint{Date: start.AddDate(0, 0, i).Format("2006-01-02"), Qty: v})
	}
	return out
}

func mcpRandomDaily(seed int64, start time.Time, n int) []DataPoint {
	r := rand.New(rand.NewSource(seed))
	out := make([]DataPoint, 0, n)
	for i := 0; i < n; i++ {
		// Mix integers, one-decimal values and thirds so float summation order matters.
		v := math.Round(r.Float64()*1000) / 10
		if i%7 == 3 {
			v = r.Float64() / 3
		}
		out = append(out, DataPoint{Date: start.AddDate(0, 0, i).Format("2006-01-02"), Qty: v})
	}
	return out
}

// --- compare_periods oracle (old Go arithmetic) ---

type oraclePeriod struct {
	From         string   `json:"from"`
	To           string   `json:"to"`
	Value        *float64 `json:"value"`
	Min          *float64 `json:"min"`
	Max          *float64 `json:"max"`
	AvgPerDay    *float64 `json:"avg_per_day_with_data"`
	DataPoints   int      `json:"data_points"`
	DaysWithData int      `json:"days_with_data"`
}

// oraclePeriodStats: an empty period has no value (nil), never 0.
func oraclePeriodStats(points []DataPoint, isSum bool) (value, lo, hi, avg *float64) {
	if len(points) == 0 {
		return nil, nil, nil, nil
	}
	sum := 0.0
	l, h := points[0].Qty, points[0].Qty
	for _, p := range points {
		sum += p.Qty
		if p.Qty < l {
			l = p.Qty
		}
		if p.Qty > h {
			h = p.Qty
		}
	}
	m := sum / float64(len(points))
	v := m
	if isSum {
		v = sum
	}
	return &v, &l, &h, &m
}

func oracleCompare(aPts, bPts []DataPoint, isSum bool) (any, *float64) {
	av, alo, ahi, aavg := oraclePeriodStats(aPts, isSum)
	bv, blo, bhi, bavg := oraclePeriodStats(bPts, isSum)
	a := oraclePeriod{From: "a0", To: "a1", Value: av, Min: alo, Max: ahi, AvgPerDay: aavg, DataPoints: len(aPts), DaysWithData: len(aPts)}
	b := oraclePeriod{From: "b0", To: "b1", Value: bv, Min: blo, Max: bhi, AvgPerDay: bavg, DataPoints: len(bPts), DaysWithData: len(bPts)}
	var changePct *float64
	if aavg != nil && bavg != nil && *aavg != 0 {
		pct := (*bavg - *aavg) / *aavg * 100
		changePct = &pct
	}
	return map[string]any{"period_a": a, "period_b": b, "change_pct": changePct}, changePct
}

// --- find_anomalies oracle ---

type oracleAnomaly struct {
	Date   string  `json:"date"`
	Value  float64 `json:"value"`
	ZScore float64 `json:"z_score"`
	Type   string  `json:"type"`
}

type oracleAnomalyReport struct {
	Mean      float64         `json:"mean"`
	StdDev    float64         `json:"stddev"`
	Anomalies []oracleAnomaly `json:"anomalies"`
}

func oracleAnomalies(points []DataPoint, sigma float64) oracleAnomalyReport {
	var sum float64
	for _, p := range points {
		sum += p.Qty
	}
	mean := sum / float64(len(points))
	var variance float64
	for _, p := range points {
		d := p.Qty - mean
		variance += d * d
	}
	stddev := math.Sqrt(variance / float64(len(points)))
	var anomalies []oracleAnomaly
	for _, p := range points {
		z := (p.Qty - mean) / stddev
		if math.Abs(z) >= sigma {
			t := "high"
			if z < 0 {
				t = "low"
			}
			anomalies = append(anomalies, oracleAnomaly{Date: p.Date, Value: p.Qty, ZScore: math.Round(z*100) / 100, Type: t})
		}
	}
	return oracleAnomalyReport{Mean: math.Round(mean*100) / 100, StdDev: math.Round(stddev*100) / 100, Anomalies: anomalies}
}

// --- get_weekly_summary oracle ---

type oracleWeek struct {
	Week       string  `json:"week"`
	Value      float64 `json:"value"`
	DataPoints int     `json:"data_points"`
}

func oracleWeekly(points []DataPoint, isSum bool) []oracleWeek {
	weekMap := map[string]*oracleWeek{}
	var weekOrder []string
	for _, p := range points {
		if len(p.Date) < 10 {
			continue
		}
		t, err := time.Parse("2006-01-02", p.Date[:10])
		if err != nil {
			continue
		}
		y, w := t.ISOWeek()
		wk := fmt.Sprintf("%d-W%02d", y, w)
		wd, ok := weekMap[wk]
		if !ok {
			wd = &oracleWeek{Week: wk}
			weekMap[wk] = wd
			weekOrder = append(weekOrder, wk)
		}
		wd.Value += p.Qty
		wd.DataPoints++
	}
	if !isSum {
		for _, wd := range weekMap {
			if wd.DataPoints > 0 {
				wd.Value /= float64(wd.DataPoints)
			}
		}
	}
	var weeks []oracleWeek
	for _, wk := range weekOrder {
		w := weekMap[wk]
		w.Value = math.Round(w.Value*100) / 100
		weeks = append(weeks, *w)
	}
	return weeks
}

// --- get_personal_records oracle ---

type oracleRecord struct {
	MaxValue float64 `json:"max_value"`
	MaxDate  string  `json:"max_date"`
	MinValue float64 `json:"min_value"`
	MinDate  string  `json:"min_date"`
}

func oracleRecords(points []DataPoint) oracleRecord {
	rec := oracleRecord{MaxValue: points[0].Qty, MinValue: points[0].Qty, MaxDate: points[0].Date, MinDate: points[0].Date}
	for _, p := range points[1:] {
		if p.Qty > rec.MaxValue {
			rec.MaxValue = p.Qty
			rec.MaxDate = p.Date
		}
		if p.Qty < rec.MinValue {
			rec.MinValue = p.Qty
			rec.MinDate = p.Date
		}
	}
	return rec
}

func TestMCPPeriodCompareMatchesGoOracle(t *testing.T) {
	db := mcpAnalyticsDB(t)
	ctx := context.Background()
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		a, b []DataPoint
	}{
		{"empty-a", nil, mcpDaily(start, 4, 5, 6)},
		{"empty-b", mcpDaily(start, 4, 5), nil},
		{"both-empty", nil, nil},
		{"single-point", mcpDaily(start, 4.2), mcpDaily(start.AddDate(0, 0, 1), 5.1)},
		{"measured-zero-both", mcpDaily(start, 0, 0), mcpDaily(start, 0)},
		{"measured-zero-b", mcpDaily(start, 4, 6), mcpDaily(start, 0, 0, 0)},
		{"zero-a-null-change", mcpDaily(start, 0, 0), mcpDaily(start, 3)},
		{"random", mcpRandomDaily(11, start, 40), mcpRandomDaily(12, start.AddDate(0, 0, 40), 31)},
	}
	for _, tc := range cases {
		for _, isSum := range []bool{false, true} {
			tc := tc
			name := tc.name + map[bool]string{false: "/avg", true: "/sum"}[isSum]
			t.Run(name, func(t *testing.T) {
				pa, pb, changePct, err := db.MCPPeriodCompare(ctx, isSum, tc.a, tc.b)
				if err != nil {
					t.Fatal(err)
				}
				gotA := oraclePeriod{From: "a0", To: "a1", Value: pa.Value, Min: pa.Min, Max: pa.Max, AvgPerDay: pa.AvgPerDay, DataPoints: pa.DataPoints, DaysWithData: pa.DaysWithData}
				gotB := oraclePeriod{From: "b0", To: "b1", Value: pb.Value, Min: pb.Min, Max: pb.Max, AvgPerDay: pb.AvgPerDay, DataPoints: pb.DataPoints, DaysWithData: pb.DaysWithData}
				want, _ := oracleCompare(tc.a, tc.b, isSum)
				wantMap := want.(map[string]any)
				got := map[string]any{"period_a": gotA, "period_b": gotB, "change_pct": changePct}
				if mcpMustJSON(t, got) != mcpMustJSON(t, wantMap) {
					t.Fatalf("compare_periods differ:\nwant %s\ngot  %s", mcpMustJSON(t, wantMap), mcpMustJSON(t, got))
				}
			})
		}
	}
}

func TestMCPMetricAnomaliesMatchesGoOracle(t *testing.T) {
	db := mcpAnalyticsDB(t)
	ctx := context.Background()
	start := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	series := mcpRandomDaily(21, start, 60)
	series[17].Qty = 400 // clear high outlier
	series[40].Qty = -50 // clear low outlier
	oracle := oracleAnomalies(series, 2)
	if len(oracle.Anomalies) == 0 {
		t.Fatal("fixture must contain anomalies")
	}
	// A point whose |z| equals the threshold exactly must be flagged (>=).
	edgeSigma := math.Abs((oracle.Anomalies[0].Value - oracleAnomaliesMean(series)) / oracleAnomaliesStd(series))

	cases := []struct {
		name   string
		points []DataPoint
		sigma  float64
	}{
		{"outliers-2sigma", series, 2},
		{"outliers-1.5sigma", series, 1.5},
		{"edge-sigma-equal", series, edgeSigma},
		{"few-points", series[:2], 2},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			scan, err := db.MCPMetricAnomalies(ctx, tc.points, tc.sigma)
			if err != nil {
				t.Fatal(err)
			}
			if len(tc.points) < 3 {
				if scan.Enough {
					t.Fatalf("expected not enough data, got %+v", scan)
				}
				return
			}
			want := oracleAnomalies(tc.points, tc.sigma)
			got := oracleAnomalyReport{Mean: scan.Mean, StdDev: scan.StdDev}
			for _, p := range scan.Points {
				if p.IsAnomaly {
					kind := p.Kind
					got.Anomalies = append(got.Anomalies, oracleAnomaly{Date: p.Date, Value: p.Value, ZScore: p.Z, Type: kind})
				}
			}
			if mcpMustJSON(t, got) != mcpMustJSON(t, want) {
				t.Fatalf("find_anomalies differ:\nwant %s\ngot  %s", mcpMustJSON(t, want), mcpMustJSON(t, got))
			}
		})
	}
}

// A zero-SD series used to produce NaN z-scores. dbt returns no anomalies.
func TestMCPMetricAnomaliesZeroSDHasNoAnomalies(t *testing.T) {
	db := mcpAnalyticsDB(t)
	ctx := context.Background()
	start := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	for name, values := range map[string][]float64{
		"constant-tenth": {0.1, 0.1, 0.1, 0.1, 0.1},
		"single-value":   {7, 7, 7},
	} {
		t.Run(name, func(t *testing.T) {
			scan, err := db.MCPMetricAnomalies(ctx, mcpDaily(start, values...), 2)
			if err != nil {
				t.Fatal(err)
			}
			if !scan.Enough {
				t.Fatal("three or more points must be enough")
			}
			for _, p := range scan.Points {
				if p.IsAnomaly {
					t.Fatalf("zero SD flagged %s", p.Date)
				}
			}
			if scan.StdDev != 0 || math.IsNaN(scan.Mean) || math.IsInf(scan.Mean, 0) {
				t.Fatalf("zero SD summary: %+v", scan)
			}
		})
	}
}

func TestMCPWeeklySummaryMatchesGoOracle(t *testing.T) {
	db := mcpAnalyticsDB(t)
	ctx := context.Background()
	// 2024-12-28 .. 2025-01-06 crosses into ISO 2025-W01. 2026-12-28 .. 2027-01-05 crosses into ISO 2026-W53.
	crossing := append(mcpRandomDaily(31, time.Date(2024, 12, 28, 0, 0, 0, 0, time.UTC), 10),
		mcpRandomDaily(32, time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC), 9)...)
	cases := []struct {
		name   string
		points []DataPoint
	}{
		{"empty", nil},
		{"single", mcpDaily(time.Date(2026, 6, 3, 0, 0, 0, 0, time.UTC), 81.5)},
		{"year-boundary", crossing},
		{"invalid-calendar-days", append(mcpDaily(time.Date(2026, 2, 27, 0, 0, 0, 0, time.UTC), 1, 2, 3, 4),
			DataPoint{Date: "2026-02-30", Qty: 50}, DataPoint{Date: "2026-02-29", Qty: 60},
			DataPoint{Date: "2026-04-31", Qty: 70}, DataPoint{Date: "2026-13-01", Qty: 80},
			DataPoint{Date: "2026-00-10", Qty: 90}, DataPoint{Date: "2024-02-29T00:00:00", Qty: 5},
			DataPoint{Date: "2026-03-01T12:00:00", Qty: 6}, DataPoint{Date: "2026-1", Qty: 7})},
		{"random", mcpRandomDaily(33, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 120)},
	}
	for _, tc := range cases {
		for _, isSum := range []bool{false, true} {
			tc := tc
			name := tc.name + map[bool]string{false: "/avg", true: "/sum"}[isSum]
			t.Run(name, func(t *testing.T) {
				weeks, err := db.MCPWeeklySummary(ctx, isSum, tc.points)
				if err != nil {
					t.Fatal(err)
				}
				type outWeek struct {
					Week       string  `json:"week"`
					Value      float64 `json:"value"`
					DataPoints int     `json:"data_points"`
				}
				var got []outWeek
				for _, w := range weeks {
					got = append(got, outWeek{Week: w.Week, Value: w.Value, DataPoints: w.DataPoints})
				}
				var want []outWeek
				for _, w := range oracleWeekly(tc.points, isSum) {
					want = append(want, outWeek{Week: w.Week, Value: w.Value, DataPoints: w.DataPoints})
				}
				if mcpMustJSON(t, got) != mcpMustJSON(t, want) {
					t.Fatalf("weekly differ:\nwant %s\ngot  %s", mcpMustJSON(t, want), mcpMustJSON(t, got))
				}
			})
		}
	}
	// The fixture is Dec 28 2024 .. Jan 6 2025 (10 days) and Dec 28 2026 .. Jan 5 2027 (9 days).
	// ISO weeks: 2024-W52 (28, 29), 2025-W01 (Dec 30 .. Jan 5), 2025-W02 (Jan 6),
	// 2026-W53 (Dec 28 .. Jan 3 2027), 2027-W01 (Jan 4, 5). Week-year, not calendar year, decides.
	weeks, err := db.MCPWeeklySummary(ctx, false, crossing)
	if err != nil {
		t.Fatal(err)
	}
	want := []MCPWeek{
		{Week: "2024-W52", DataPoints: 2}, {Week: "2025-W01", DataPoints: 7},
		{Week: "2025-W02", DataPoints: 1}, {Week: "2026-W53", DataPoints: 7},
		{Week: "2027-W01", DataPoints: 2},
	}
	if len(weeks) != len(want) {
		t.Fatalf("weeks = %+v, want %d weeks", weeks, len(want))
	}
	for i := range want {
		if weeks[i].Week != want[i].Week || weeks[i].DataPoints != want[i].DataPoints {
			t.Fatalf("week %d = %+v, want %s with %d days", i, weeks[i], want[i].Week, want[i].DataPoints)
		}
	}
}

func TestMCPPersonalRecordMatchesGoOracle(t *testing.T) {
	db := mcpAnalyticsDB(t)
	ctx := context.Background()
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		points []DataPoint
	}{
		{"single", mcpDaily(start, 12)},
		{"tie-max-and-min", mcpDaily(start, 5, 9, 2, 9, 2, 7)},          // ties go to the earliest day
		{"tie-all-equal", mcpDaily(start, 3, 3, 3)},                     // one day stands for both records
		{"tie-later-first", mcpDaily(start, 1, 4, 4.5, 0, 4.5, 0, 0.5)}, // later ties do not replace earlier
		{"random", mcpRandomDaily(41, start, 90)},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			rec, ok, err := db.MCPPersonalRecord(ctx, tc.points)
			if err != nil || !ok {
				t.Fatalf("ok=%v err=%v", ok, err)
			}
			got := oracleRecord{MaxValue: rec.MaxValue, MaxDate: rec.MaxDate, MinValue: rec.MinValue, MinDate: rec.MinDate}
			if mcpMustJSON(t, got) != mcpMustJSON(t, oracleRecords(tc.points)) {
				t.Fatalf("records differ: want %+v got %+v", oracleRecords(tc.points), got)
			}
		})
	}
	if _, ok, err := db.MCPPersonalRecord(ctx, nil); err != nil || ok {
		t.Fatalf("empty series: ok=%v err=%v", ok, err)
	}
}

func oracleAnomaliesMean(points []DataPoint) float64 {
	var sum float64
	for _, p := range points {
		sum += p.Qty
	}
	return sum / float64(len(points))
}

func oracleAnomaliesStd(points []DataPoint) float64 {
	mean := oracleAnomaliesMean(points)
	var variance float64
	for _, p := range points {
		d := p.Qty - mean
		variance += d * d
	}
	return math.Sqrt(variance / float64(len(points)))
}

func TestMCPDailyAnomaliesUsesOnlyPriorCalendarDays(t *testing.T) {
	db := mcpAnalyticsDB(t)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	points := mcpDaily(start, 9, 11, 9, 11, 9, 11, 9, 11, 9, 11, 9, 11, 9, 11, 100, 9999)
	scan, err := db.MCPDailyAnomalies(t.Context(), points, 2, "2026-01-14")
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Points) != 3 || scan.Scored != 2 || scan.Points[0].IsAnomaly {
		t.Fatalf("%+v", scan)
	}
	p := scan.Points[1]
	if !p.IsAnomaly || p.BaselineN != 14 || p.Median == nil || *p.Median != 10 || p.Z != math.Round(90/1.4826*100)/100 {
		t.Fatalf("%+v", p)
	}
	points[15].Date = "2026-03-01"
	scan, err = db.MCPDailyAnomalies(t.Context(), points, 2, "2026-03-01")
	if err != nil || scan.Scored != 0 || len(scan.Points) != 1 || scan.Points[0].BaselineN != 0 {
		t.Fatalf("%+v %v", scan, err)
	}
}

func TestMCPPeriodChangeUsesMeasuredDays(t *testing.T) {
	db := mcpAnalyticsDB(t)
	a, b, pct, err := db.MCPPeriodCompare(t.Context(), true, mcpDaily(time.Now(), 10, 10), mcpDaily(time.Now(), 10, 10, 10))
	if err != nil || pct == nil || *pct != 0 || *a.Value != 20 || *b.Value != 30 {
		t.Fatalf("%+v %+v %v %v", a, b, pct, err)
	}
}
