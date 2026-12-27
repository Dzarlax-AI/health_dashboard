package storage

import "testing"

// Resting heart rate, SpO2 and breathing are each device's own estimate: the day is one
// device's (watch, then ring), in the cache, the raw chart and the latest value.
func TestDailyVendorEstimatesComeFromOneDevice(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const both, ringOnly = "2026-10-15", "2026-10-16"
	var points []MetricPoint
	add := func(metric, unit, date, source string, values ...float64) {
		for i, v := range values {
			points = append(points, MetricPoint{MetricName: metric, Units: unit, Source: source, Qty: v,
				Date: date + " 0" + string(rune('1'+i)) + ":00:00 +0000"})
		}
	}
	add("resting_heart_rate", "bpm", both, "Apple Watch", 62, 64)
	add("resting_heart_rate", "bpm", both, "RingConn", 48)
	add("resting_heart_rate", "bpm", ringOnly, "RingConn", 49)
	add("blood_oxygen_saturation", "%", both, "Apple Watch", 94, 96)
	add("blood_oxygen_saturation", "%", both, "RingConn", 99)
	add("respiratory_rate", "count/min", both, "Apple Watch", 14)
	add("respiratory_rate", "count/min", both, "RingConn", 16)
	insertHRVRepairPoints(t, db, points)
	check := func(state, metric, date string, want, lo, hi float64) {
		t.Helper()
		got, err := db.GetMetricData(metric, date, date+" 23:59:59", "day", "AVG")
		if err != nil || len(got) != 1 || got[0].Qty != want || got[0].Min != lo || got[0].Max != hi {
			t.Fatalf("%s %s %s: got %+v, err %v", state, metric, date, got, err)
		}
	}
	for _, state := range []string{"raw", "cached"} {
		if state == "cached" {
			for _, d := range []string{both, ringOnly} {
				if err := db.upsertHourlyAvgForDate(d); err != nil {
					t.Fatal(err)
				}
			}
		}
		check(state, "resting_heart_rate", both, 63, 62, 64)
		check(state, "resting_heart_rate", ringOnly, 49, 49, 49)
		check(state, "blood_oxygen_saturation", both, 95, 94, 96)
		check(state, "respiratory_rate", both, 14, 14, 14)
	}
	latest, err := db.GetLatestMetricValues()
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]float64{}
	for _, v := range latest {
		found[v.Metric] = v.Value
	}
	if found["resting_heart_rate"] != 49 || found["blood_oxygen_saturation"] != 95 {
		t.Fatalf("latest values: %+v", found)
	}
	if err := db.writeDailyScores(both, liveDailySQL(false)); err != nil {
		t.Fatal(err)
	}
	var rhr, spo2, resp float64
	if err := db.pool.QueryRow(t.Context(), `SELECT rhr_avg, spo2_avg, resp_avg FROM daily_scores WHERE date=$1`, both).Scan(&rhr, &spo2, &resp); err != nil {
		t.Fatal(err)
	}
	if rhr != 63 || spo2 != 95 || resp != 14 {
		t.Fatalf("daily cache: rhr %v spo2 %v resp %v", rhr, spo2, resp)
	}
}

func TestDailyAverageChartUsesEqualSourceWeights(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const date = "2026-10-15"
	cases := []struct {
		metric, unit string
		base         float64
		// The day is base+day in [base, base+high]: vo2_max averages the sources,
		// breathing takes the first by name.
		day, high float64
	}{
		{"vo2_max", "mL/kg/min", 35, 4, 7},
		{"respiratory_rate", "count/min", 12, 1, 2},
	}
	var points []MetricPoint
	for _, c := range cases {
		for _, hour := range []struct {
			stamp, source string
			delta         float64
		}{
			{"09:00", "A", 0}, {"10:00", "A", 2}, {"09:00", "B", 7},
		} {
			points = append(points, MetricPoint{MetricName: c.metric, Units: c.unit, Date: date + " " + hour.stamp + ":00 +0000", Source: hour.source, Qty: c.base + hour.delta})
		}
	}
	insertHRVRepairPoints(t, db, points)
	for _, state := range []string{"raw", "cached"} {
		if state == "cached" {
			if err := db.upsertHourlyAvgForDate(date); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range cases {
			got, err := db.GetMetricData(c.metric, date, date+" 23:59:59", "day", "AVG")
			if err != nil || len(got) != 1 || got[0].Qty != c.base+c.day || got[0].Min != c.base || got[0].Max != c.base+c.high {
				t.Fatalf("%s %s: got %+v, err %v", state, c.metric, got, err)
			}
			perSource, err := db.GetMetricDataBySource(c.metric, date, date+" 23:59:59", "day", "AVG")
			if err != nil || len(perSource) != 2 {
				t.Fatalf("%s %s per source: %+v, err %v", state, c.metric, perSource, err)
			}
			want := map[string]float64{"A": c.base + 1, "B": c.base + 7}
			for _, series := range perSource {
				expected, ok := want[series.Source]
				if !ok || len(series.Points) != 1 || series.Points[0].Qty != expected {
					t.Fatalf("%s %s per source: %+v", state, c.metric, series)
				}
			}
			minutes, err := db.GetMetricData(c.metric, date, date+" 23:59:59", "minute", "AVG")
			if err != nil || len(minutes) != 2 || minutes[0].Qty != c.base+3.5 || minutes[1].Qty != c.base+2 {
				t.Fatalf("%s %s minute: %+v, err %v", state, c.metric, minutes, err)
			}

		}
	}
}

func TestRawChartWholeDayIncludesFinalSecond(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	const day = "2026-10-15"
	const next = "2026-10-16"
	for _, c := range []struct{ metric, unit, bucket, agg string }{
		{"heart_rate", "bpm", "hour", "AVG"},
		{"resting_heart_rate", "bpm", "day", "AVG"},
		{"active_energy", "kcal", "minute", "SUM"},
		{"step_count", "count", "minute", "SUM"},
	} {
		t.Run(c.metric, func(t *testing.T) {
			insertHRVRepairPoints(t, db, []MetricPoint{
				{MetricName: c.metric, Units: c.unit, Source: "Watch", Date: day + " 23:59:59 +0100", Qty: 10},
				{MetricName: c.metric, Units: c.unit, Source: "Watch", Date: next + " 00:00:00 +0100", Qty: 90},
			})
			for _, to := range []string{day + " 23:59:59", day + " 23:59:59 +0100", next} {
				points, err := db.metricDataRaw(c.metric, day, to, c.bucket, c.agg)
				if err != nil || len(points) != 1 || points[0].Qty != 10 {
					t.Fatalf("combined through %q: %+v, %v", to, points, err)
				}
				sources, err := db.metricDataBySourceRaw(c.metric, day, to, c.bucket, c.agg)
				if err != nil || len(sources) != 1 || len(sources[0].Points) != 1 || sources[0].Points[0].Qty != 10 {
					t.Fatalf("per source through %q: %+v, %v", to, sources, err)
				}
			}
		})
	}
}
