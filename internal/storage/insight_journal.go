package storage

import (
	"context"
	"encoding/json"
	"log"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"health-receiver/internal/ai"
)

// Bound once by the isolated tenant initializer, never by a request parameter.
type journalAccess struct {
	schema string
	verify func(context.Context) bool
}

func (s *DB) ConfigureInsightJournal(schema string, verify func(context.Context) bool) {
	if schema != "" && verify != nil {
		s.journalAccess.Store(&journalAccess{schema, verify})
	}
}

func (s *DB) journalAllowed(ctx context.Context, schema string) bool {
	a := s.journalAccess.Load()
	return a != nil && a.schema == schema && a.verify(ctx)
}

var journalWriteFailures atomic.Uint64

func journalFailure() {
	log.Printf("AI journal writes missed=%d", journalWriteFailures.Add(1))
}

// The sink is synchronous per run. A failed diagnostic write must never
// consume the provider retry or change the outcome of the leased publication.
type journalRun struct {
	db                        *DB
	runID                     uuid.UUID
	date, lang, slot, workout string
	last                      ai.JournalAttempt
}

func (s *DB) journalContext(ctx context.Context, date, lang, slot, workout string) (context.Context, *journalRun) {
	access := s.journalAccess.Load()
	if access == nil {
		return ctx, nil
	}
	check, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if !access.verify(check) {
		journalFailure()
		return ctx, nil
	}
	runID, err := uuid.NewV7()
	if err != nil {
		journalFailure()
		return ctx, nil
	}
	j := &journalRun{db: s, runID: runID, date: date, lang: lang, slot: slot, workout: workout}
	ctx = ai.WithJournalStart(ctx, func(n int, t time.Time) {
		j.write(ai.JournalAttempt{Number: n, StartedAt: t, Reason: "started"}, "pending")
	})
	return ai.WithInsightJournal(ctx, j.record), j
}

func (j *journalRun) record(a ai.JournalAttempt) {
	outcome := "rejected"
	switch a.Reason {
	case "provider_error", "review_error":
		outcome = "failed"
	case "ready", "no_added_value":
		outcome = "pending"
	}
	j.last = a
	j.write(a, outcome)
}

// Only the caller knows whether a validated attempt won its lease.
func (j *journalRun) publication(saved bool, err error) {
	if j == nil || (j.last.Reason != "ready" && j.last.Reason != "no_added_value") {
		return
	}
	outcome := "saved"
	switch {
	case err != nil:
		outcome = "failed"
		j.last.Reason = "save_failed"
	case !saved:
		outcome = "superseded"
		j.last.Reason = "not_published"
	case j.last.Reason == "no_added_value":
		outcome = "empty"
	}
	j.write(j.last, outcome)
}

func (j *journalRun) write(a ai.JournalAttempt, outcome string) {
	raw, err := json.Marshal(a)
	if err != nil {
		journalFailure()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	_, err = j.db.pool.Exec(ctx, `INSERT INTO ai_insight_attempts
 (id,run_id,number,started_at,date,lang,slot,workout_id,outcome,reason,payload)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
 ON CONFLICT(run_id,number) DO UPDATE
 SET outcome=excluded.outcome,reason=excluded.reason,payload=excluded.payload
 WHERE ai_insight_attempts.outcome='pending'`,
		uuid.New(), j.runID, a.Number, a.StartedAt, j.date, j.lang, j.slot, j.workout, outcome, a.Reason, string(raw))
	if err != nil {
		journalFailure()
	}
}

func (s *DB) purgeInsightJournal(ctx context.Context) error {
	for {
		tag, err := s.pool.Exec(ctx, `DELETE FROM ai_insight_attempts WHERE id IN
 (SELECT id FROM ai_insight_attempts WHERE started_at<=now()-interval '2160 hours'
 ORDER BY started_at,id LIMIT 500)`)
		if err != nil || tag.RowsAffected() < 500 {
			return err
		}
	}
}

// Retention is independent of AI eligibility and the capture switch.
func (s *DB) RunInsightJournalRetention(ctx context.Context) {
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := s.purgeInsightJournal(bounded)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Print("AI journal cleanup unavailable")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
