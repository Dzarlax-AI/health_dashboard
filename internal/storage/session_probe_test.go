//go:build insightpilot

package storage

import (
	"context"
	"testing"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

func TestPilotComparisonWindow(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if _, err := db.SessionProbe(ctx, "{}"); err == nil {
		t.Fatal("live source accepted")
	}
	sql := dbtmetrics.PilotSessionSQL(`(select i::text external_id,case when i=1 then 'Walk' else 'Tennis' end name,
 ts start_time,ts+interval '1 hour' end_time,case when i=0 then 3600 else 2700 end duration_sec,ts received_at,
 case when i=2 then null else 130 end avg_hr_bpm,150 max_hr_bpm,100 energy_kcal,2 distance_km,
 0 hr_z1_sec,0 hr_z2_sec,0 hr_z3_sec,0 hr_z4_sec,0 hr_z5_sec
 from (select i,'2026-10-10 10:00Z'::timestamptz-i*interval '1 day' ts from generate_series(-1,4)i) a) src`)
	var key string
	if err := db.pool.QueryRow(ctx, "select encode(sha256(convert_to(current_schema()||':0','UTF8')),'hex')").Scan(&key); err != nil {
		t.Fatal(err)
	}
	var n, d int
	var hr, energy, km, r *int
	err := db.pool.QueryRow(ctx, sql, "2026-10-10", time.Date(2026, 10, 10, 20, 0, 0, 0, time.UTC), "UTC", key, `{"2026-10-07":60,"2026-10-08":70,"2026-10-09":80,"2026-10-11":100}`).Scan(&n, &d, &hr, &energy, &km, &r)
	if err != nil || n != 3 || d != 1 || hr != nil || r == nil || *r != 70 {
		t.Fatal("unexpected comparison", n, d, hr, r, err)
	}
}
