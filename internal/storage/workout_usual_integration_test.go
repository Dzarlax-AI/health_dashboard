package storage

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// The Activity workouts and the day facts read one usual workout
// (workout_usual_v1): the same sessions, filters and values.
func TestWorkoutUsualIsOneForBothReaders(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	now := time.Date(2026, 7, 20, 18, 0, 0, 0, time.UTC)
	location := db.reportTZLocationContext(ctx)

	add := func(id, name string, daysAgo int, seconds int, pulse *float64) {
		t.Helper()
		start := now.AddDate(0, 0, -daysAgo).Add(-2 * time.Hour)
		if _, err := db.pool.Exec(ctx, `insert into workouts (external_id, name, start_time, end_time, duration_sec, avg_hr_bpm)
			values ($1, $2, $3, $4, $5, $6)`, id, name, start, start.Add(time.Duration(seconds)*time.Second), seconds, pulse); err != nil {
			t.Fatal(err)
		}
	}
	hr := func(v float64) *float64 { return &v }
	add("today", "Tennis", 0, 60*60, hr(140))
	// Five are taken: the sixth, the one older than 180 days, the other sport and
	// the ten-second record are not.
	add("p1", "Tennis", 1, 30*60+20, hr(100.4))
	add("junk", "Tennis", 2, 10, hr(200))
	add("p2", "Tennis", 3, 40*60+20, hr(110.4))
	add("p3", "Tennis", 5, 50*60+20, nil)
	add("p4", "Tennis", 8, 30*60+20, hr(120.4))
	add("p5", "Tennis", 13, 30*60+20, nil)
	add("p6", "Tennis", 21, 300*60, hr(180))
	add("old", "Tennis", 200, 300*60, hr(180))
	add("walk", "Walking", 1, 300*60, hr(180))
	// Two earlier sessions are not a usual one.
	add("yoga-today", "Yoga", 0, 20*60, hr(90))
	add("yoga-1", "Yoga", 2, 20*60, hr(90))
	add("yoga-2", "Yoga", 4, 20*60, hr(90))

	wantMinutes := (30*60 + 20 + 40*60 + 20 + 50*60 + 20 + 30*60 + 20 + 30*60 + 20) / 5.0 / 60
	wantPulse := (100.4 + 110.4 + 120.4) / 3

	facts, err := db.workoutsBefore(ctx, now.In(location).Format(time.DateOnly), now)
	if err != nil {
		t.Fatal(err)
	}
	var tennis, yoga bool
	for _, w := range facts {
		switch w.Name {
		case "Tennis":
			tennis = true
			if w.UsualMinutes == nil || math.Abs(*w.UsualMinutes-wantMinutes) > 1e-9 || w.UsualHR == nil || math.Abs(*w.UsualHR-wantPulse) > 1e-9 {
				t.Fatalf("day facts usual = %v %v, want %v %v", w.UsualMinutes, w.UsualHR, wantMinutes, wantPulse)
			}
		case "Yoga":
			yoga = true
			if w.UsualMinutes != nil || w.UsualHR != nil {
				t.Fatal("a usual from two sessions")
			}
		}
	}
	if !tennis || !yoga {
		t.Fatalf("day facts workouts: %+v", facts)
	}

	sessions, err := db.sessions(ctx, now.In(location).Format(time.DateOnly), "en", now, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, w := range sessions {
		switch w.name {
		case "Tennis":
			seen++
			// The displayed values are the day facts' ones, rounded.
			want := fmt.Sprintf("Average of the previous five sessions: %.0f min", math.Round(wantMinutes))
			if w.card.Comparison != want {
				t.Fatalf("comparison = %q, want %q", w.card.Comparison, want)
			}
			// Longer than usual, and a higher pulse than it.
			if !strings.Contains(w.fact.EditorSummary, "Дольше среднего по пяти предыдущим") {
				t.Fatal(w.fact.EditorSummary)
			}
		case "Yoga":
			seen++
			if w.card.Comparison != "" || strings.Contains(w.fact.EditorSummary, "среднего") {
				t.Fatalf("a usual from two sessions: %q", w.card.Comparison)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("sessions: %d", seen)
	}
}
