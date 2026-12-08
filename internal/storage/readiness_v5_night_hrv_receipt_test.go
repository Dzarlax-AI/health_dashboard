package storage

import (
	"encoding/json"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// Production-shaped live HRV (readiness v5): the iOS app sends heart_rate_variability samples as
// {"qty", "date", "source"} only, with no method and no HealthKit identifier, in a receipt of the live JSON
// metrics contract. The observation model classes them unknown_method / live_unattributed; formula 5 counts
// them as SDNN (the only HealthKit HRV type) and keeps every other HRV rule.

type prodHRVSample struct {
	date   string
	qty    float64
	method string // explicit method key, "" for none (the production shape)
}

// seedProdHRVReceipt writes one receipt of the given content type and one live metric point per sample.
func seedProdHRVReceipt(t *testing.T, db *DB, contentType, source string, samples []prodHRVSample) {
	t.Helper()
	var data []map[string]any
	for _, s := range samples {
		m := map[string]any{"qty": s.qty, "date": s.date, "source": source}
		if s.method != "" {
			m["method"] = s.method
		}
		data = append(data, m)
	}
	payload, err := json.Marshal(map[string]any{"data": map[string]any{"metrics": []any{
		map[string]any{"name": "heart_rate_variability", "units": "ms", "data": data}}}})
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := db.pool.QueryRow(t.Context(), `insert into health_records(automation_name,content_type,payload) values('synthetic',$1,$2) returning id`,
		contentType, string(payload)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, s := range samples {
		if _, err := db.pool.Exec(t.Context(), `insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
			values('heart_rate_variability',$1,$2,'ms',$3,'live','ok',$4)`, s.date, source, s.qty, id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadinessV5ProductionShapedLiveHRVCountsAsSDNN(t *testing.T) {
	const (
		day    = "2036-03-20"
		source = "Alexey’s Ultra" // typographic apostrophe, as the watch names itself
	)
	// The night is 23:00 UTC (day-1) to 06:00 UTC; dates are local +0100 renderings.
	counted := []prodHRVSample{
		{date: "2036-03-20 00:30:00 +0100", qty: 40}, {date: "2036-03-20 02:00:16 +0100", qty: 44},
		{date: "2036-03-20 03:30:00 +0100", qty: 48}, {date: "2036-03-20 05:00:41 +0100", qty: 52},
	}
	excluded := []prodHRVSample{
		{date: "2036-03-20 01:15:00 +0100", qty: 99, method: "rmssd"},                              // explicit other method
		{date: "2036-03-20 04:00:00 +0100", qty: 61}, {date: "2036-03-20 03:00:00 +0000", qty: 71}, // one instant, two values
		{date: "2036-03-20 12:00:00 +0100", qty: 88}, // daytime
	}
	for name, tc := range map[string]struct {
		contentType string
		wantHRV     bool
	}{
		"live metrics contract":   {"application/json; metrics-contract=2", true},
		"plain live json receipt": {"application/json", true},
		"another receipt type":    {"text/plain", false},
	} {
		t.Run(name, func(t *testing.T) {
			db, done := testDB(t)
			defer done()
			seedNightVitals(t, db, day, day, "true", "'e1'", `((day-1)::text||' 23:00:00+00')::timestamptz`, `(day::text||' 06:00:00+00')::timestamptz`)
			if _, err := db.pool.Exec(t.Context(), `delete from metric_points where metric_name='heart_rate_variability'`); err != nil {
				t.Fatal(err)
			}
			seedProdHRVReceipt(t, db, tc.contentType, source, append(append([]prodHRVSample{}, counted...), excluded...))
			analyzeV5(t, db)
			row := v5Nights(t, db, day)[day]
			if row == nil || row.HR == nil {
				t.Fatalf("night missing: %+v", row)
			}
			if !tc.wantHRV {
				if row.HRV != nil {
					t.Fatalf("a receipt outside the live JSON types must not count: %+v", row.HRV)
				}
				return
			}
			h := row.HRV
			if h == nil || h.Value != 46 || h.N != 4 || h.Source != source || h.Method != "sdnn" || row.HRVQuality != "final" {
				t.Fatalf("HRV of the night: %+v quality=%q (want median 46 of 4 points, %s, sdnn, final)", h, row.HRVQuality, source)
			}
			// The same observations stay unknown_method in the observation model itself.
			var status string
			var n int
			if err := db.pool.QueryRow(t.Context(), `select analytic_status, count(*) from (`+
				dbtmetrics.ReadinessHRVObservationSQL("'2000-01-01'", "'2100-01-01'")+`) o where qty = 40 group by 1`).Scan(&status, &n); err != nil || status != "unknown_method" || n != 1 {
				t.Fatalf("observation status of a counted sample: %q n=%d err=%v", status, n, err)
			}
		})
	}
}
