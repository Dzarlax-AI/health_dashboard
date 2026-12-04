package storage

import (
	"context"
	"testing"
)

// daily_scores has no wrist temperature. The supplement must reach the dated
// rows, because the aligned alert window reads Daily and ignores the
// compacted slice whenever dated rows exist.
func TestSupplementWristTempFillsDatedRows(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	recordID := insertTestRawRecord(t, db, "wrist-temp-supplement")
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, hrv_avg)
		SELECT to_char(date '2026-09-10' - i, 'YYYY-MM-DD'), 50 FROM generate_series(0, 20) i`); err != nil {
		t.Fatalf("seed daily scores: %v", err)
	}
	// Temperature on every other day only, so a compacted slice would shift.
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality)
		SELECT $1, 'wrist_temperature', 'degC', to_char(date '2026-09-10' - i, 'YYYY-MM-DD') || ' 03:00:00 +0000',
		       0.1 * i + 0.1, 'Apple Watch', 'ok' FROM generate_series(0, 20, 2) i`, recordID); err != nil {
		t.Fatalf("seed wrist temperature: %v", err)
	}
	data := db.rawMetricsFromDailyScoresAt("2026-09-10", true)
	if data == nil || len(data.Daily) == 0 {
		t.Fatal("no cache-backed window")
	}
	db.supplementWristTemp(data, "2026-09-10")
	if len(data.WristTemp) != 11 {
		t.Fatalf("compacted slice len %d, want 11", len(data.WristTemp))
	}
	seen := 0
	for _, row := range data.Daily {
		var day int
		for i := 0; i <= 20; i++ {
			if row.Date == subtractDays("2026-09-10", i) {
				day = i
				break
			}
		}
		if day%2 == 1 {
			if row.WristTemp != nil {
				t.Fatalf("%s has wrist temp %v, want none", row.Date, *row.WristTemp)
			}
			continue
		}
		want := 0.1*float64(day) + 0.1
		if row.WristTemp == nil || *row.WristTemp < want-1e-6 || *row.WristTemp > want+1e-6 {
			t.Fatalf("%s wrist temp %v, want %v", row.Date, row.WristTemp, want)
		}
		seen++
	}
	if seen == 0 {
		t.Fatal("no dated row received a wrist temperature")
	}
}
