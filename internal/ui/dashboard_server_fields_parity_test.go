package ui

import (
	"context"
	"math"
	"sort"
	"testing"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// webActivityComparison is a faithful port of activityComparison() in
// apps/web/src/features/health-detail/model.ts (the oracle for
// activity_vs_usual_v1). It returns the percent of usual and the newest point.
func webActivityComparison(points []storage.DataPoint) (pct int, current storage.DataPoint, baseline float64, days int, ok bool) {
	var pts []storage.DataPoint
	for _, p := range points {
		if !math.IsNaN(p.Qty) && !math.IsInf(p.Qty, 0) {
			pts = append(pts, p)
		}
	}
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].Date > pts[j].Date })
	if len(pts) < 8 {
		return
	}
	current = pts[0]
	rest := pts[1:]
	if len(rest) > 30 {
		rest = rest[:30]
	}
	var sum float64
	for _, p := range rest {
		sum += p.Qty
	}
	baseline = sum / float64(len(rest))
	days = len(rest)
	if !(baseline > 0) {
		return
	}
	pct = int(math.Max(0, math.Floor(current.Qty/baseline*100+0.5)))
	return pct, current, baseline, days, true
}

func stepSeries(start string, qty ...float64) []storage.DataPoint {
	d, _ := time.Parse(time.DateOnly, start)
	out := make([]storage.DataPoint, len(qty))
	for i, q := range qty {
		out[i] = storage.DataPoint{Date: d.AddDate(0, 0, i).Format(time.DateOnly), Qty: q}
	}
	return out
}

func repeatQty(n int, v float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func TestActivityVsUsualMatchesWebRule(t *testing.T) {
	db, _, cleanup := testTenantDB(t)
	defer cleanup()
	long := append(repeatQty(40, 1000), 4321)
	cases := map[string][]storage.DataPoint{
		"empty":            nil,
		"seven-points":     stepSeries("2031-01-01", repeatQty(7, 100)...),
		"eight-points":     stepSeries("2031-01-01", append(repeatQty(7, 100), 150)...),
		"zero-baseline":    stepSeries("2031-01-01", append(repeatQty(7, 0), 50)...),
		"window-capped-30": stepSeries("2030-11-01", long...),
		"current-zero":     stepSeries("2031-01-01", append(repeatQty(9, 800), 0)...),
		"over-100":         stepSeries("2031-01-01", append(repeatQty(9, 500), 2500)...),
		"half-rounds-up":   stepSeries("2031-01-01", append(repeatQty(8, 200), 201)...),
		"non-finite":       stepSeries("2031-01-01", append(repeatQty(8, 100), math.NaN(), 120)...),
		"datetime-dates": func() []storage.DataPoint {
			p := stepSeries("2031-01-01", append(repeatQty(8, 100), 90)...)
			for i := range p {
				p[i].Date += " 00:00:00"
			}
			return p
		}(),
		// Today has no row yet: the newest row is yesterday's and keeps its own date.
		"today-missing": stepSeries("2031-01-01", append(repeatQty(10, 6000), 7200)...),
		// Rows arrive newest first (late correction of an older day does not reorder).
		"unsorted": func() []storage.DataPoint {
			p := stepSeries("2031-01-01", 100, 200, 300, 400, 500, 600, 700, 800, 900)
			p[0], p[8] = p[8], p[0]
			return p
		}(),
	}
	for name, points := range cases {
		want, cur, base, days, ok := webActivityComparison(points)
		got, err := db.ActivityVsUsual(context.Background(), points)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !ok {
			if got != nil {
				t.Errorf("%s: expected nil, got %+v", name, *got)
			}
			continue
		}
		if got == nil {
			t.Errorf("%s: missing result, want pct %d", name, want)
			continue
		}
		wantDate := cur.Date
		if len(wantDate) > 10 {
			wantDate = wantDate[:10]
		}
		wantProgress := want
		if wantProgress > 100 {
			wantProgress = 100
		}
		if got.PctOfUsual != want || got.ProgressPct != wantProgress || got.BaselineDays != days || got.Date != wantDate ||
			math.Abs(got.Value-cur.Qty) > 1e-9 || math.Abs(got.BaselineAvg-base) > 1e-9 {
			t.Errorf("%s: sql=%+v oracle pct=%d days=%d date=%s value=%v base=%v", name, *got, want, days, wantDate, cur.Qty, base)
		}
	}
}

// The sleep tile rule (the branch order of the former web tile, minus its
// average fallback, which the owner rule replaces with "latest value and its
// date"): a non-provisional score wins; else the latest night with hours above
// zero, with its own date; else nothing. Every case states its expected tile.
func TestSleepTileMatchesRule(t *testing.T) {
	db, _, cleanup := testTenantDB(t)
	defer cleanup()
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		name string
		in   storage.SleepTileInput
		want health.SleepTile
	}{
		{"nothing", storage.SleepTileInput{}, health.SleepTile{Mode: "none"}},
		{"final-score", storage.SleepTileInput{ScorePct: f(82), Confidence: "final", ScoreDate: "2031-01-05"}, health.SleepTile{Mode: "score", Value: 82, Date: "2031-01-05"}},
		{"partial-score", storage.SleepTileInput{ScorePct: f(64), Confidence: "partial", ScoreDate: "2031-01-05"}, health.SleepTile{Mode: "score", Value: 64, Date: "2031-01-05"}},
		{"zero-score", storage.SleepTileInput{ScorePct: f(0), Confidence: "final", ScoreDate: "2031-01-05"}, health.SleepTile{Mode: "score", Value: 0, Date: "2031-01-05"}},
		{"provisional-no-night", storage.SleepTileInput{ScorePct: f(70), Confidence: "provisional", ScoreDate: "2031-01-05"}, health.SleepTile{Mode: "none"}},
		{"provisional-night", storage.SleepTileInput{ScorePct: f(70), Confidence: "provisional", ScoreDate: "2031-01-05", NightHours: f(7.25), NightDate: "2031-01-04"}, health.SleepTile{Mode: "duration", Value: 7.25, Date: "2031-01-04"}},
		{"no-score-night", storage.SleepTileInput{Confidence: "missing", ScoreDate: "2031-01-05", NightHours: f(6.5), NightDate: "2031-01-03"}, health.SleepTile{Mode: "duration", Value: 6.5, Date: "2031-01-03"}},
		{"score-wins-over-night", storage.SleepTileInput{ScorePct: f(55), Confidence: "low", ScoreDate: "2031-01-05", NightHours: f(8), NightDate: "2031-01-05"}, health.SleepTile{Mode: "score", Value: 55, Date: "2031-01-05"}},
		// A night of zero hours is no night: it never shows as 0 h with a date.
		{"zero-night", storage.SleepTileInput{NightHours: f(0), NightDate: "2031-01-04"}, health.SleepTile{Mode: "none"}},
		{"zero-night-provisional-score", storage.SleepTileInput{ScorePct: f(70), Confidence: "provisional", ScoreDate: "2031-01-05", NightHours: f(0), NightDate: "2031-01-04"}, health.SleepTile{Mode: "none"}},
		{"zero-night-final-score", storage.SleepTileInput{ScorePct: f(77), Confidence: "final", ScoreDate: "2031-01-05", NightHours: f(0), NightDate: "2031-01-04"}, health.SleepTile{Mode: "score", Value: 77, Date: "2031-01-05"}},
		{"negative-night", storage.SleepTileInput{NightHours: f(-1), NightDate: "2031-01-04"}, health.SleepTile{Mode: "none"}},
		{"tiny-night", storage.SleepTileInput{NightHours: f(0.01), NightDate: "2031-01-04"}, health.SleepTile{Mode: "duration", Value: 0.01, Date: "2031-01-04"}},
	}
	for _, c := range cases {
		got, err := db.SleepTile(context.Background(), c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got.Mode != c.want.Mode || got.Date != c.want.Date || math.Abs(got.Value-c.want.Value) > 1e-9 {
			t.Errorf("%s: sql=%+v want=%+v", c.name, *got, c.want)
		}
	}
}

// Activity arrived today but sleep only yesterday: the tile shows yesterday's
// night with its own date (same night as /api/sleep/nights?latest=1), not "none".
func TestSleepTileFallsBackToLatestNightWithoutTodaysSleep(t *testing.T) {
	db, schema, cleanup := testTenantDB(t)
	defer cleanup()
	if _, err := sharedTenantPool.Exec(t.Context(), `ALTER TABLE metric_points ADD COLUMN IF NOT EXISTS quality TEXT NOT NULL DEFAULT 'ok'`); err != nil {
		t.Fatal(err)
	}
	// A date without a row here keeps the total the phone sent.
	if _, err := sharedTenantPool.Exec(t.Context(), `CREATE TABLE IF NOT EXISTS grid_sleep_days (
	date TEXT NOT NULL,
	source TEXT NOT NULL,
	night_hours DOUBLE PRECISION NOT NULL,
	nap_hours DOUBLE PRECISION NOT NULL,
	total_hours DOUBLE PRECISION NOT NULL,
	deep_hours DOUBLE PRECISION,
	rem_hours DOUBLE PRECISION,
	core_hours DOUBLE PRECISION,
	unspecified_hours DOUBLE PRECISION,
	awake_hours DOUBLE PRECISION,
	provisional BOOLEAN NOT NULL,
	rule_version INTEGER NOT NULL,
	computed_at TIMESTAMPTZ NOT NULL,
	PRIMARY KEY (date)
)`); err != nil {
		t.Fatal(err)
	}
	id, err := db.InsertRaw(storage.Record{ContentType: "application/json", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	points := []storage.MetricPoint{
		{MetricName: "sleep_total", Units: "hr", Date: "2031-05-09 07:00:00 +0000", Qty: 7.25, Source: "Watch"},
		{MetricName: "step_count", Units: "count", Date: "2031-05-10 09:00:00 +0000", Qty: 1200, Source: "Watch"},
	}
	if err := db.InsertPoints(id, points); err != nil {
		t.Fatal(err)
	}
	for _, p := range points {
		if _, err := sharedTenantPool.Exec(t.Context(), `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,min_val,max_val,sample_count)
			VALUES ($1,$2,$3,$4,$4,$4,1)`, p.MetricName, p.Date[:13]+":00", p.Source, p.Qty); err != nil {
			t.Fatal(err)
		}
	}
	_ = schema
	b := &health.BriefingResponse{Date: "2031-05-10", Sleep: &health.SleepAnalysis{}}
	tile := (&Handler{}).sleepTile(context.Background(), db, b)
	if tile == nil || tile.Mode != "duration" || tile.Date != "2031-05-09" || math.Abs(tile.Value-7.25) > 1e-9 {
		t.Fatalf("tile=%+v", tile)
	}
}
