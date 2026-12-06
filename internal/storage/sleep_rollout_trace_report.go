package storage

import (
	"context"
	"errors"
	"time"
)

// SleepServingTraceRead is one served reader's answer path and latency.
type SleepServingTraceRead struct {
	Reader      string                 `json:"reader"`
	Handled     bool                   `json:"handled"` // false: the ordinary (non-rollout) path answers
	Path        ServingPath            `json:"path"`
	Dates       map[string]ServingPath `json:"dates,omitempty"`
	Publication *RolloutPublication    `json:"publication,omitempty"`
	ElapsedMS   int64                  `json:"elapsed_ms"`
}

// SleepServingTraceReport labels which path (served, projection or legacy)
// answers each sleep date of the rollout readers. It runs the same reader
// code as the server, each in its read-only rollout snapshot with the public
// reader's deadline, under the process flags of the calling process; it
// writes nothing. A reader that the rollout does not handle is answered by the
// ordinary path and is not run, so its elapsed_ms times only the rollout
// lookup; compare latency over HTTP.
type SleepServingTraceReport struct {
	Today string                  `json:"today"`
	Days  int                     `json:"days"`
	Flags SleepRolloutFlags       `json:"flags"`
	Reads []SleepServingTraceRead `json:"reads"`
}

// TraceSleepServing reports the briefing (with the readiness explanation when
// the tenant enabled it), the readiness history of days and the sleep summary
// of the days ending today.
func (s *DB) TraceSleepServing(ctx context.Context, days int) (SleepServingTraceReport, error) {
	if !s.sleepRolloutTenant {
		return SleepServingTraceReport{}, errors.New("serving trace requires a restricted tenant")
	}
	days = ReadinessHistoryDays(days)
	report := SleepServingTraceReport{Today: s.Today(), Days: days, Flags: SleepRolloutFlagsFromEnv()}
	add := func(reader string, run func() (bool, *ServingTrace, error)) error {
		started := time.Now()
		handled, trace, err := run()
		if err != nil {
			return err
		}
		read := SleepServingTraceRead{Reader: reader, Handled: handled, Path: ServingPathLegacy,
			ElapsedMS: time.Since(started).Milliseconds()}
		if trace != nil {
			read.Path, read.Dates, read.Publication = trace.Path, trace.Dates, trace.Publication
		}
		report.Reads = append(report.Reads, read)
		return nil
	}
	if err := add("briefing", func() (bool, *ServingTrace, error) {
		_, handled, trace, err := s.sleepRolloutBriefingTraced("en", false)
		return handled, trace, err
	}); err != nil {
		return report, err
	}
	if err := add("readiness_history", func() (bool, *ServingTrace, error) {
		// The public reader's bound: a long history must not hold the snapshot.
		historyCtx, cancel := context.WithTimeout(ctx, servedSleepHistoryTimeout)
		defer cancel()
		return s.readSleepRolloutSnapshotTraced(historyCtx, true, func(unit *DB, publication SleepRolloutPublication) error {
			_, err := unit.servedSleepReadinessHistory(historyCtx, publication, days)
			return err
		})
	}); err != nil {
		return report, err
	}
	from := subtractDays(report.Today, days-1)
	err := add("sleep_summary", func() (bool, *ServingTrace, error) {
		summaryCtx, cancel := queryCtx() // the public summary's bound
		defer cancel()
		return s.readSleepRolloutSnapshotTraced(summaryCtx, true, func(unit *DB, publication SleepRolloutPublication) error {
			_, err := unit.servedSleepSummary(summaryCtx, publication, from, report.Today)
			return err
		})
	})
	return report, err
}
