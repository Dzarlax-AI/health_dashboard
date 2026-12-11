package storage

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// StageTimings collects the wall time of named stages of one request. It
// records only stage names and durations, never values. A nil *StageTimings
// is valid and records nothing, so instrumented code costs one nil check when
// no request asked for timings.
type StageTimings struct {
	mu      sync.Mutex
	entries []StageTiming
}

// StageTiming is one recorded stage. A stage that ran more than once in the
// request (for example once per language) is summed under its name.
type StageTiming struct {
	Name     string
	Duration time.Duration
	Count    int
}

type stageTimingsKey struct{}

// WithStageTimings returns a context that carries t to the instrumented
// storage reads of one request.
func WithStageTimings(ctx context.Context, t *StageTimings) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, stageTimingsKey{}, t)
}

// StageTimingsFrom returns the collector carried by ctx, or nil.
func StageTimingsFrom(ctx context.Context) *StageTimings {
	if ctx == nil {
		return nil
	}
	t, _ := ctx.Value(stageTimingsKey{}).(*StageTimings)
	return t
}

// Track starts a stage and returns the function that ends it. Safe for
// concurrent stages.
func (t *StageTimings) Track(name string) func() {
	if t == nil {
		return func() {}
	}
	start := time.Now()
	return func() { t.Add(name, time.Since(start)) }
}

// Add records d under name.
func (t *StageTimings) Add(name string, d time.Duration) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.entries {
		if t.entries[i].Name == name {
			t.entries[i].Duration += d
			t.entries[i].Count++
			return
		}
	}
	t.entries = append(t.entries, StageTiming{Name: name, Duration: d, Count: 1})
}

// Entries returns a copy of the recorded stages in first-start order.
func (t *StageTimings) Entries() []StageTiming {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]StageTiming(nil), t.entries...)
}

// ServerTimingHeader renders the stages and total as a Server-Timing header
// value (https://www.w3.org/TR/server-timing/), durations in milliseconds.
func (t *StageTimings) ServerTimingHeader(total time.Duration) string {
	parts := make([]string, 0, len(t.Entries())+1)
	for _, e := range t.Entries() {
		parts = append(parts, fmt.Sprintf("%s;dur=%s", e.Name, formatMillis(e.Duration)))
	}
	parts = append(parts, "total;dur="+formatMillis(total))
	return strings.Join(parts, ", ")
}

// LogFields renders the stages as space-separated name_ms=value pairs.
func (t *StageTimings) LogFields() string {
	entries := t.Entries()
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		parts = append(parts, e.Name+"_ms="+formatMillis(e.Duration))
	}
	return strings.Join(parts, " ")
}

func formatMillis(d time.Duration) string {
	return fmt.Sprintf("%.1f", float64(d.Microseconds())/1000)
}
