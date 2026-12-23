package storage

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// A ring's walk carries no pulse: it takes the average the watch measured
// meanwhile, whichever of the two reaches the server first.
func TestWorkoutPulseFromWatch(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "Europe/Belgrade"}); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(loc).Truncate(time.Second)
	record, err := db.InsertRaw(Record{Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	points := func(source string, start time.Time, step time.Duration, values ...float64) {
		t.Helper()
		var batch []MetricPoint
		for i, v := range values {
			batch = append(batch, MetricPoint{MetricName: "heart_rate", Units: "count/min", Source: source, Qty: v,
				Date: start.Add(time.Duration(i) * step).Format("2006-01-02 15:04:05 -0700")})
		}
		if err := db.InsertPoints(record, batch); err != nil {
			t.Fatal(err)
		}
	}
	walk := func(id string, start time.Time, minutes int) Workout {
		return Workout{ExternalID: id, Name: "Walking", StartTime: start, EndTime: start.Add(time.Duration(minutes) * time.Minute),
			DurationSec: float64(minutes) * 60, SourceName: "RingConn"}
	}
	save := func(w Workout) {
		t.Helper()
		if err := db.UpsertWorkout(record, w); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id, want string) {
		t.Helper()
		var pulse *float64
		var from, source *string
		if err := db.pool.QueryRow(ctx, `select avg_hr_bpm, pulse_source, source_name from workouts where external_id=$1`, id).Scan(&pulse, &from, &source); err != nil {
			t.Fatal(err)
		}
		got := "none"
		if pulse != nil {
			got = fmt.Sprint(math.Round(*pulse))
		}
		for _, v := range []*string{from, source} {
			if v == nil {
				got += " -"
			} else {
				got += " " + *v
			}
		}
		if got != want {
			t.Fatalf("%s: got %q, want %q", id, got, want)
		}
	}
	repair := func() {
		t.Helper()
		if err := db.RepairHistoricalDependencies(ctx, []string{now.Format(time.DateOnly)}, "Europe/Belgrade", now); err != nil {
			t.Fatal(err)
		}
	}

	// The watch first, the ring's own low readings beside it, one bad value.
	early := now.Add(-30 * time.Hour)
	points("Apple Watch", early.Add(time.Minute), 5*time.Minute, 100, 110, 120, 5)
	points("RingConn", early.Add(2*time.Minute), 3*time.Minute, 60, 61, 62, 63, 64, 65)
	points("Apple Watch", early.Add(-time.Minute), time.Minute, 180)
	first := walk("first", early, 20)
	save(first)
	check("first", "110 Apple Watch RingConn")

	// The same upload again changes nothing and marks nothing dirty. An app
	// that does not send the source keeps the stored one.
	generation := func() (n string) {
		t.Helper()
		if err := db.pool.QueryRow(ctx, `select value from settings where key='_cache_maintenance_v1'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := generation()
	first.SourceName = ""
	save(first)
	check("first", "110 Apple Watch RingConn")
	if generation() != before {
		t.Fatal("a repeated workout marked its dates dirty")
	}

	// The workout first: a repair fills it once the watch's readings are in.
	late := walk("late", now.Add(-26*time.Hour), 20)
	save(late)
	check("late", "none - RingConn")
	points("Apple Watch", late.StartTime, 5*time.Minute, 90, 100, 110)
	repair()
	check("late", "100 Apple Watch RingConn")

	// Two readings, or three in an hour, are not an average.
	short := walk("short", now.Add(-22*time.Hour), 10)
	points("Apple Watch", short.StartTime, 5*time.Minute, 90, 100)
	save(short)
	check("short", "none - RingConn")
	long := walk("long", now.Add(-20*time.Hour), 60)
	points("Apple Watch", long.StartTime, 5*time.Minute, 90, 100, 110)
	save(long)
	check("long", "none - RingConn")

	// New times take the borrowed pulse back; a reported one is never replaced.
	first.EndTime = first.StartTime.Add(4 * time.Minute)
	first.DurationSec = 240
	save(first)
	check("first", "none - RingConn")
	first = walk("first", early, 20)
	save(first)
	check("first", "110 Apple Watch RingConn")
	first.EndTime = first.StartTime
	save(first)
	check("first", "none - RingConn")
	reported := 140.0
	late.AvgHRBPM = &reported
	save(late)
	repair()
	check("late", "140 - RingConn")

	// A usual pulse needs three earlier workouts with one, not three workouts.
	facts, err := db.workoutsBefore(ctx, now.Format(time.DateOnly), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range facts {
		if w.UsualHR != nil {
			t.Fatalf("usual pulse %v from fewer than three", *w.UsualHR)
		}
	}

	// The card names both devices, the facts of the AI note neither.
	first = walk("first", early, 20)
	save(first)
	feed, err := db.ActivityWorkouts(ctx, "ru", 7, now, AIConfig{})
	if err != nil {
		t.Fatal(err)
	}
	card := feed.Sessions[len(feed.Sessions)-1]
	if text := fmt.Sprint(card.Metrics); !strings.Contains(text, "{Средний пульс 110 уд/мин}") ||
		!strings.Contains(text, "{Источник RingConn}") || !strings.Contains(text, "{Источник пульса Apple Watch}") {
		t.Fatal(text)
	}
	sessions, err := db.sessions(ctx, now.Format(time.DateOnly), "ru", now, 7, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range sessions {
		if text := fmt.Sprint(w.analysisInput("ru")); strings.Contains(text, "RingConn") || strings.Contains(text, "Apple Watch") {
			t.Fatal("a device name reached the AI facts: " + text)
		}
	}
}

func TestCleanSourceName(t *testing.T) {
	if got := cleanSourceName(" Ring\n\x00Conn "); got != "RingConn" {
		t.Fatalf("%q", got)
	}
	if got := cleanSourceName(strings.Repeat("ж", 200)); len([]rune(got)) != 128 {
		t.Fatal(len(got))
	}
}
