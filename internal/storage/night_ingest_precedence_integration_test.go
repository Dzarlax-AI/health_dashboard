package storage

import (
	"testing"
	"time"

	"health-receiver/internal/health"
)

// Precedence of one night between ordinary and history receipts: ordinary wins
// whatever the processing order, and the total, the stages and the canonical night
// follow the same decision.
func TestNightIngestPrecedence(t *testing.T) {
	const day = "2026-09-20"
	noon, _ := time.Parse(time.RFC3339, day+"T12:00:00Z")
	const watch, ring = "Apple Watch", "RingConn"
	type receipt struct {
		history  bool
		source   string
		capture  string
		hours    float64
		deep     float64
		deepAt   string
		sequence int // receipt order; the steps below give the processing order
	}
	complete, partial := health.NightCaptureComplete, health.NightCapturePartial
	for _, tc := range []struct {
		name   string
		steps  []receipt // in processing order
		source string    // canonical night afterwards
		hours  float64
		deep   map[string]float64 // stored deep sleep of the watch
	}{
		{"history finishes a partial night of the same device",
			[]receipt{{false, watch, partial, 5, 1, "01:00", 1}, {true, watch, complete, 7, 1.5, "01:00", 2}},
			watch, 7, map[string]float64{"01:00": 1.5}},
		{"history of one device keeps the complete ordinary night of another",
			[]receipt{{false, watch, partial, 3, 0, "", 1}, {false, ring, complete, 8, 0, "", 2}, {true, watch, complete, 7, 0, "", 3}},
			ring, 8, nil},
		{"history of a device without a night keeps the ordinary night of another",
			[]receipt{{false, ring, complete, 8, 0, "", 1}, {true, watch, complete, 7, 0, "", 2}},
			ring, 8, nil},
		{"an ordinary correction processed after a later history receipt wins",
			[]receipt{{true, watch, complete, 7, 1, "01:00", 2}, {false, watch, complete, 6, 2, "02:00", 1}},
			watch, 6, map[string]float64{"02:00": 2}},
		{"partial, then history, then the delayed ordinary correction",
			[]receipt{{false, watch, partial, 5, 0, "", 1}, {true, watch, complete, 7, 0, "", 3}, {false, watch, complete, 6, 0, "", 2}},
			watch, 6, nil},
		{"history brings no stages into an ordinary night that has its own",
			[]receipt{{false, watch, complete, 6, 2, "02:00", 1}, {true, watch, complete, 7, 1, "01:00", 2}},
			watch, 6, map[string]float64{"02:00": 2}},
		{"history fills the stages an ordinary night came without",
			[]receipt{{false, watch, complete, 6, 0, "", 1}, {true, watch, complete, 7, 1, "01:00", 2}},
			watch, 6, map[string]float64{"01:00": 1}},
	} {
		for _, replay := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "", true: ", replayed"}[replay], func(t *testing.T) {
				db, cleanup := testDB(t)
				defer cleanup()
				ctx := t.Context()
				ids := map[int]int64{}
				for sequence := 1; sequence <= len(tc.steps); sequence++ {
					for _, step := range tc.steps {
						if step.sequence != sequence {
							continue
						}
						ids[sequence] = insertTestRawRecord(t, db, "night-precedence")
						kind := "all"
						if step.history {
							kind = "history"
						}
						if _, err := db.pool.Exec(ctx, `UPDATE health_records SET processing_kind=$2, received_at=$3 WHERE id=$1`,
							ids[sequence], kind, noon.Add(time.Duration(sequence)*time.Hour)); err != nil {
							t.Fatal(err)
						}
					}
				}
				for _, step := range tc.steps {
					point := MetricPoint{MetricName: "night_sleep_total", Date: day + " 07:00:00 +0000", Source: step.source, Units: "hr", Qty: step.hours}
					points := []MetricPoint{point}
					if step.deep > 0 {
						points = append(points, MetricPoint{MetricName: "sleep_deep", Date: day + " " + step.deepAt + ":00 +0000", Source: step.source, Units: "hr", Qty: step.deep})
					}
					generation := time.Duration(step.sequence).String()
					coverage := NightSleepCoverageCommitment{
						WakeDate: day, MetricDate: point.Date, Source: step.source, SourceEpoch: "fixture",
						CaptureCompleteness: step.capture, CoverageGeneration: generation, InputHash: generation,
						CoveredIntervalStart: noon.AddDate(0, 0, -1), CoveredIntervalEnd: noon,
					}
					insert := db.InsertAcceptedPointsWithDates
					if replay {
						insert = db.ReplayAcceptedPointsWithDates
					}
					if _, _, err := insert(ids[step.sequence], points, []NightSleepCoverageCommitment{coverage}); err != nil {
						t.Fatal(err)
					}
				}
				var source, capture string
				var hours float64
				if err := db.pool.QueryRow(ctx, `SELECT source, capture_completeness, duration_hours FROM completed_night_sleep WHERE wake_date=$1`, day).
					Scan(&source, &capture, &hours); err != nil {
					t.Fatal(err)
				}
				if source != tc.source || capture != complete || float32(hours) != float32(tc.hours) {
					t.Fatalf("night = %s %s %g, want %s complete %g", source, capture, hours, tc.source, tc.hours)
				}
				rows, err := db.pool.Query(ctx, `SELECT substring(date,12,5), qty FROM metric_points WHERE metric_name='sleep_deep' AND source=$1`, watch)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				stored := map[string]float64{}
				for rows.Next() {
					var at string
					var qty float64
					if err := rows.Scan(&at, &qty); err != nil {
						t.Fatal(err)
					}
					stored[at] = qty
				}
				if len(stored) != len(tc.deep) {
					t.Fatalf("deep sleep = %v, want %v", stored, tc.deep)
				}
				for at, qty := range tc.deep {
					if float32(stored[at]) != float32(qty) {
						t.Fatalf("deep sleep = %v, want %v", stored, tc.deep)
					}
				}
			})
		}
	}
}
