package handler

import (
	"testing"

	"health-receiver/internal/health"
)

// A strange source name costs the name, never the workouts of the payload.
func TestWorkoutSourceNameIsLenient(t *testing.T) {
	const times = `"start":"2026-12-23 10:00:00 +0100","end":"2026-12-23 10:20:00 +0100"`
	list, err := parseWorkoutsBody([]byte(`{"data":{"workouts":[
		{"id":"a",` + times + `,"sourceName":"RingConn"},{"id":"b",` + times + `,"sourceName":5},
		{"id":"c",` + times + `,"sourceName":{"name":"x"}},{"id":"d",` + times + `,"sourceName":"Ring\u0000Conn"},{"id":"e",` + times + `}]}}`))
	if err != nil || len(list) != 5 {
		t.Fatalf("%d workouts, %v", len(list), err)
	}
	for i, want := range []string{"RingConn", "", "", "Ring\x00Conn", ""} {
		w, err := convertHAEWorkout(list[i], health.HRZones{}, nil)
		if err != nil || w.SourceName != want {
			t.Fatalf("%s: %q, %v", list[i].ID, w.SourceName, err)
		}
	}
}
