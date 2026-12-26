package storage

import (
	"context"
	"testing"
	"time"
)

func TestWorkoutPulseShape(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	record, err := db.InsertRaw(Record{Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 6, 30, 10, 0, 30, 0, time.UTC)
	add := func(id, source string, at time.Time, perMinute, minutes int, pulse func(m int) float64) string {
		t.Helper()
		var batch []MetricPoint
		for m := 0; m < minutes+4; m++ {
			for i := range perMinute {
				batch = append(batch, MetricPoint{MetricName: "heart_rate", Units: "count/min", Source: source, Qty: pulse(m),
					Date: at.Add(time.Duration(m)*time.Minute + time.Duration(i*60/perMinute)*time.Second).In(time.FixedZone("", 7200)).Format("2006-01-02 15:04:05 -0700")})
			}
		}
		if err := db.InsertPoints(record, batch); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertWorkout(record, Workout{ExternalID: id, Name: "Badminton", StartTime: at, EndTime: at.Add(time.Duration(minutes) * time.Minute), DurationSec: float64(minutes) * 60}); err != nil {
			t.Fatal(err)
		}
		var public string
		if err := db.pool.QueryRow(ctx, `select encode(sha256(convert_to(current_schema() || ':' || external_id, 'UTF8')), 'hex') from workouts where external_id=$1`, id).Scan(&public); err != nil {
			t.Fatal(err)
		}
		return public
	}
	game := func(m int) float64 {
		switch {
		case m < 10:
			return 100
		case m >= 54 && m < 57:
			return 160
		case m >= 57:
			return 120
		}
		return 130
	}
	shape, end, err := db.workoutPulseShape(ctx, add("game", "Apple Watch", start, 6, 60, game))
	if err != nil || shape == nil || !end.Equal(start.Add(time.Hour)) {
		t.Fatalf("game: %v %v %v", shape, end, err)
	}
	if !shape.CalmStart || shape.PeakAt == nil || *shape.PeakAt != 0.925 || shape.Fell == nil || *shape.Fell != 40 {
		t.Fatalf("game: %+v", shape)
	}
	even, _, err := db.workoutPulseShape(ctx, add("even", "Apple Watch", start.Add(3*time.Hour), 6, 40, func(int) float64 { return 120 }))
	if err != nil || even == nil || even.CalmStart || even.PeakAt != nil || even.Fell != nil {
		t.Fatalf("even: %+v %v", even, err)
	}
	for id, c := range map[string]struct {
		source             string
		perMinute, minutes int
	}{"sparse": {"Apple Watch", 1, 60}, "ring": {"RingConn", 6, 60}, "brief": {"Apple Watch", 6, 15}} {
		start = start.Add(24 * time.Hour)
		if got, _, err := db.workoutPulseShape(ctx, add(id, c.source, start, c.perMinute, c.minutes, game)); err != nil || got != nil {
			t.Errorf("%s: %+v %v", id, got, err)
		}
	}
}
