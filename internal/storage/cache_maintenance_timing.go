package storage

import (
	"log"
	"sync"
	"time"
)

// maintenanceLogf is the sink for the phase timing lines (tests replace it).
var maintenanceLogf = log.Printf

// maintenanceTimer turns the runner's units into one structured log line per
// finished phase and one per run. It only measures: it never changes what the
// runner does and costs a few time.Now calls per unit.
//
// Phase line:
//
//	cache_maintenance_phase phase=<p> dates=<n> units=<n> seconds=<s> retries=<n> longest_gate_hold_ms=<ms>
//
// seconds is wall time from the phase's first unit to its last one, so it
// includes waits for the gate, journal commits and rolled-back attempts.
// retries counts ladder step-downs (a rolled-back unit retried in smaller
// units); longest_gate_hold_ms is the longest single background hold of
// cacheMu by a unit of the phase, journal advance included.
//
// Run line:
//
//	cache_maintenance_run identity=<id> result=<ok|error> seconds=<s> phases=<n> retries=<n> longest_gate_hold_ms=<ms>
//
// The historical repair path (RepairHistoricalDependencies) logs the same two
// lines with the prefix historical_repair and identity=<from>..<to>.
type maintenanceTimer struct {
	kind     string // log line prefix
	now      func() time.Time
	logf     func(string, ...any)
	identity string
	started  time.Time
	phases   int
	retries  int
	maxHold  time.Duration

	phase      string
	phaseStart time.Time
	phaseEnd   time.Time
	dates      int
	units      int
	phRetries  int
	phMaxHold  time.Duration

	// shared is set by lane() on a parent timer and its lane timers: it
	// serializes log lines and the merge of a lane's totals into the parent.
	shared *sync.Mutex
}

// enableLanes must be called once, before any goroutine calls lane.
func (t *maintenanceTimer) enableLanes() { t.shared = &sync.Mutex{} }

// lane returns a timer for one concurrently running phase loop. It logs
// through the same sink with the same line format; the caller must finish it
// with t.merge(lane) once the lane has stopped. A timer is not safe for
// concurrent use, so every goroutine gets its own lane.
func (t *maintenanceTimer) lane() *maintenanceTimer {
	return &maintenanceTimer{kind: t.kind, now: t.now, logf: t.logf, identity: t.identity, started: t.started, shared: t.shared}
}

// merge logs the lane's open phase and adds its totals to the run line.
func (t *maintenanceTimer) merge(lane *maintenanceTimer) {
	lane.flush()
	t.shared.Lock()
	defer t.shared.Unlock()
	t.phases += lane.phases
	t.retries += lane.retries
	if lane.maxHold > t.maxHold {
		t.maxHold = lane.maxHold
	}
}

func newMaintenanceTimer(identity string) *maintenanceTimer {
	t := &maintenanceTimer{kind: "cache_maintenance", now: time.Now, logf: maintenanceLogf, identity: identity}
	t.started = t.now()
	return t
}

func newRepairTimer(from, to string) *maintenanceTimer {
	t := newMaintenanceTimer(from + ".." + to)
	t.kind = "historical_repair"
	return t
}

// unit records one finished attempt of phase: dates is the span it completed
// (0 for a rolled-back attempt), hold the time the gate was held, retried that
// the attempt rolled back and the runner stepped down to smaller units.
// unitStart is when the attempt began waiting for the gate.
func (t *maintenanceTimer) unit(phase string, dates int, unitStart time.Time, hold time.Duration, retried bool) {
	if phase != t.phase {
		t.flush()
		t.phase, t.phaseStart = phase, unitStart
	}
	t.phaseEnd = t.now()
	t.dates += dates
	t.units++
	if retried {
		t.phRetries++
	}
	if hold > t.phMaxHold {
		t.phMaxHold = hold
	}
}

// flush logs the open phase, if any.
func (t *maintenanceTimer) flush() {
	if t.phase == "" {
		return
	}
	if t.shared != nil {
		t.shared.Lock()
	}
	t.logf("%s_phase phase=%s dates=%d units=%d seconds=%.3f retries=%d longest_gate_hold_ms=%d",
		t.prefix(), t.phase, t.dates, t.units, t.phaseEnd.Sub(t.phaseStart).Seconds(), t.phRetries, t.phMaxHold.Milliseconds())
	if t.shared != nil {
		t.shared.Unlock()
	}
	t.phases++
	t.retries += t.phRetries
	if t.phMaxHold > t.maxHold {
		t.maxHold = t.phMaxHold
	}
	t.phase, t.dates, t.units, t.phRetries, t.phMaxHold = "", 0, 0, 0, 0
}

// finish logs the run line (after the last phase line).
func (t *maintenanceTimer) finish(result string) {
	t.flush()
	t.logf("%s_run identity=%s result=%s seconds=%.3f phases=%d retries=%d longest_gate_hold_ms=%d",
		t.prefix(), t.identity, result, t.now().Sub(t.started).Seconds(), t.phases, t.retries, t.maxHold.Milliseconds())
}

func (t *maintenanceTimer) prefix() string {
	if t.kind == "" {
		return "cache_maintenance"
	}
	return t.kind
}
