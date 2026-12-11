package ui

import (
	"bytes"
	"log"
	"regexp"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/storage"
)

// The briefing timing line carries stage names and milliseconds only.
func TestBriefingTimingLogLine(t *testing.T) {
	var logs bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() { log.SetOutput(previous); log.SetFlags(flags) }()

	timings := &storage.StageTimings{}
	timings.Add("daily_window", 12*time.Millisecond)
	timings.Add("illness", 40*time.Millisecond)
	logBriefingTimings(timings, time.Now().Add(-50*time.Millisecond), "ok")
	line := strings.TrimSpace(logs.String())
	if !regexp.MustCompile(`^\[BRIEFING_TIMING\] result=ok total_ms=[0-9]+\.[0-9] daily_window_ms=12\.0 illness_ms=40\.0$`).MatchString(line) {
		t.Fatalf("timing line %q", line)
	}
}
