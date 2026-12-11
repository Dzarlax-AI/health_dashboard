package storage

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestStageTimingsNilIsANoOp(t *testing.T) {
	var timings *StageTimings
	timings.Track("x")()
	timings.Add("y", time.Second)
	if timings.Entries() != nil || StageTimingsFrom(context.Background()) != nil {
		t.Fatal("a nil collector must record nothing")
	}
	if ctx := WithStageTimings(context.Background(), nil); StageTimingsFrom(ctx) != nil {
		t.Fatal("a nil collector must not be attached")
	}
}

func TestStageTimingsHeaderAndLogFields(t *testing.T) {
	timings := &StageTimings{}
	ctx := WithStageTimings(context.Background(), timings)
	if StageTimingsFrom(ctx) != timings {
		t.Fatal("collector not carried by the context")
	}
	timings.Add("daily_window", 12500*time.Microsecond)
	timings.Add("illness", 40*time.Millisecond)
	timings.Add("daily_window", 500*time.Microsecond) // summed under one name
	got := timings.ServerTimingHeader(100 * time.Millisecond)
	want := "daily_window;dur=13.0, illness;dur=40.0, total;dur=100.0"
	if got != want {
		t.Fatalf("header = %q, want %q", got, want)
	}
	if fields := timings.LogFields(); fields != "daily_window_ms=13.0 illness_ms=40.0" {
		t.Fatalf("log fields = %q", fields)
	}
	if entries := timings.Entries(); len(entries) != 2 || entries[0].Count != 2 {
		t.Fatalf("entries = %+v", entries)
	}
	if strings.ContainsAny(got, "\r\n") {
		t.Fatal("header must be a single line")
	}
}
