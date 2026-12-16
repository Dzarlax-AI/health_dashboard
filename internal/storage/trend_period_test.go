package storage

import (
	"testing"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

func TestTrendPeriodCompare(t *testing.T) {
	db, done := testDB(t)
	defer done()
	end := time.Date(2031, 3, 10, 0, 0, 0, 0, time.UTC)
	day := func(age int) string { return end.AddDate(0, 0, -age).Format(time.DateOnly) }
	policy := &dbtmetrics.TrendsPolicy{SDFactor: 0.5, MinShare: 0.5, MinDays: 4, Metrics: []dbtmetrics.TrendsMetric{
		{Key: "readiness", Good: "above", Adverse: "below", MinDelta: 1},
		{Key: "sleep_duration", Adverse: "below", MinDelta: 0.5},
	}}
	run := func(days int, pts []TrendPeriodPoint) map[string]TrendPeriodRow {
		t.Helper()
		rows, err := db.TrendPeriodCompare(t.Context(), day(0), days, policy, pts)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || rows[0].Metric != "readiness" || rows[1].Metric != "sleep_duration" {
			t.Fatalf("rows not in policy order: %+v", rows)
		}
		out := map[string]TrendPeriodRow{}
		for _, r := range rows {
			out[r.Metric] = r
		}
		return out
	}
	series := func(metric string, from, to int, v func(age int) float64) (out []TrendPeriodPoint) {
		for age := from; age <= to; age++ {
			out = append(out, TrendPeriodPoint{Metric: metric, Date: day(age), Value: v(age)})
		}
		return out
	}

	// Full history: readiness rises from ~60 to ~70, sleep drops 7.5 h -> 6.5 h.
	full := append(series("readiness", 0, 13, func(a int) float64 {
		if a < 7 {
			return 70 + float64(a%2)
		}
		return 60 + float64(a%2)
	}), series("sleep_duration", 0, 13, func(a int) float64 {
		if a < 7 {
			return 6.5
		}
		return 7.5
	})...)
	// The unfinished today must not count.
	full = append(full, TrendPeriodPoint{Metric: "readiness", Date: day(-1), Value: 0})
	r := run(7, full)
	rd, sl := r["readiness"], r["sleep_duration"]
	if rd.Status != "better" || rd.CurDays != 7 || rd.PrevDays != 7 || rd.CurFrom != day(6) || rd.CurTo != day(0) || rd.PrevFrom != day(13) || rd.PrevTo != day(7) || rd.Need != 4 {
		t.Fatalf("readiness: %+v", rd)
	}
	if sl.Status != "worse" || sl.Delta == nil || *sl.Delta != -1 || sl.Threshold == nil || *sl.Threshold != 0.5 {
		t.Fatalf("sleep: %+v", sl)
	}
	// Sleep moved 2 thresholds, readiness 10 / max(1, 0.5*sd) -> readiness ranks first.
	if rd.Rank == nil || *rd.Rank != 1 || sl.Rank == nil || *sl.Rank != 2 {
		t.Fatalf("ranks: %v %v", rd.Rank, sl.Rank)
	}

	// Three scattered measurements: not enough in either period, no delta.
	sparse := []TrendPeriodPoint{{"readiness", day(1), 50}, {"readiness", day(5), 80}, {"readiness", day(9), 40}}
	r = run(7, sparse)
	if r["readiness"].Status != "insufficient" || r["readiness"].Delta != nil || r["readiness"].Rank != nil || r["sleep_duration"].CurDays != 0 {
		t.Fatalf("sparse: %+v", r)
	}

	// Two empty weeks inside a 30-day period keep the period comparable (16 >= 15 days).
	gappy := series("readiness", 0, 59, func(int) float64 { return 65 })
	var kept []TrendPeriodPoint
	for _, p := range gappy {
		if p.Date > day(27) && p.Date <= day(13) {
			continue
		}
		kept = append(kept, p)
	}
	r = run(30, kept)
	if g := r["readiness"]; g.Status != "stable" || g.CurDays != 16 || g.Need != 15 || g.Rank != nil {
		t.Fatalf("gappy: %+v", g)
	}

	// A measured zero stays a value: a stable series with one 0 still counts the day.
	zero := series("sleep_duration", 0, 13, func(a int) float64 { return 7 })
	zero[3].Value = 0
	if z := run(7, zero)["sleep_duration"]; z.CurDays != 7 || z.Status == "insufficient" {
		t.Fatalf("zero: %+v", z)
	}

	// Duplicate rows of a day are averaged, not counted twice.
	dup := append(series("readiness", 0, 13, func(int) float64 { return 60 }), TrendPeriodPoint{"readiness", day(2), 80})
	if d := run(7, dup)["readiness"]; d.CurDays != 7 {
		t.Fatalf("dup: %+v", d)
	}
}
