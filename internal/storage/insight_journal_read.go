package storage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"health-receiver/internal/ai"
)

type InsightJournalPage struct {
	Items      []InsightJournalEntry `json:"items"`
	NextCursor string                `json:"next_cursor,omitempty"`
}

type InsightJournalEntry struct {
	ID             string           `json:"id"`
	RunID          string           `json:"run_id"`
	Number         int              `json:"number"`
	StartedAt      time.Time        `json:"started_at"`
	Date           string           `json:"date"`
	Lang           string           `json:"lang"`
	Slot           string           `json:"slot"`
	WorkoutID      string           `json:"workout_id,omitempty"`
	Outcome        string           `json:"outcome"`
	Reason         string           `json:"reason"`
	PromptRevision string           `json:"prompt_revision"`
	ReviewRevision string           `json:"review_revision"`
	Author         ai.JournalStage  `json:"author"`
	Review         ai.JournalStage  `json:"review"`
	Text           string           `json:"text,omitempty"`
	Title          string           `json:"title,omitempty"`
	Action         string           `json:"action,omitempty"`
	Facts          []ai.JournalFact `json:"facts,omitempty"`
}

type InsightJournalQuery struct{ ID, From, To, Slot, Outcome, Cursor string }

var ErrJournalForbidden = errors.New("journal access denied")

// Page whole runs, ordered by their first attempt. A second attempt cannot
// move its run past the cursor. The cursor is the last returned run ID.
func (s *DB) InsightJournal(ctx context.Context, schema string, q InsightJournalQuery) (InsightJournalPage, error) {
	page := InsightJournalPage{Items: []InsightJournalEntry{}}
	if !s.journalAllowed(ctx, schema) {
		return page, ErrJournalForbidden
	}
	const query = `
 WITH visible AS (
 SELECT id,run_id,number,started_at,date,lang,slot,workout_id,outcome,reason
 FROM ai_insight_attempts WHERE started_at > now() - interval '2160 hours'
 ), runs AS (
 SELECT run_id,min(started_at) AS first_at FROM visible GROUP BY run_id
 ), selected AS (
 SELECT * FROM runs WHERE ($1='' OR (first_at,run_id)<(SELECT first_at,run_id FROM runs WHERE run_id=nullif($1,'')::uuid))
 AND EXISTS (SELECT FROM visible v WHERE v.run_id=runs.run_id
 AND ($2='' OR v.id=nullif($2,'')::uuid)
 AND ($3='' OR v.date >= $3) AND ($4='' OR v.date <= $4)
 AND ($5='' OR v.slot=$5) AND ($6='' OR v.outcome=$6))
 ORDER BY first_at DESC,run_id DESC LIMIT 21
 )
 SELECT v.id::text,v.run_id::text,v.number,v.started_at,v.date,v.lang,v.slot,v.workout_id,v.outcome,v.reason,
 CASE WHEN $2='' THEN a.payload - ARRAY['text','title','action','facts'] ELSE a.payload END
 FROM selected JOIN visible v USING(run_id) JOIN ai_insight_attempts a ON a.id=v.id
 WHERE ($2='' OR v.id=nullif($2,'')::uuid) AND ($6='' OR v.outcome=$6)
 ORDER BY selected.first_at DESC,v.run_id DESC,v.number`
	rows, err := s.pool.Query(ctx, query, q.Cursor, q.ID, q.From, q.To, q.Slot, q.Outcome)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	var last string
	runs := 0
	for rows.Next() {
		var e InsightJournalEntry
		var raw []byte
		if err = rows.Scan(&e.ID, &e.RunID, &e.Number, &e.StartedAt, &e.Date, &e.Lang, &e.Slot, &e.WorkoutID, &e.Outcome, &e.Reason, &raw); err != nil {
			return page, err
		}
		if e.RunID != last {
			if runs == 20 {
				page.NextCursor = last
				break
			}
			runs++
			last = e.RunID
		}
		var data ai.JournalAttempt
		if err = json.Unmarshal(raw, &data); err != nil {
			return page, err
		}
		e.PromptRevision, e.ReviewRevision = data.PromptRevision, data.ReviewRevision
		e.Author, e.Review = data.Author, data.Review
		if q.ID != "" {
			e.Text, e.Title, e.Action, e.Facts = data.Text, data.Title, data.Action, data.Facts
		}
		page.Items = append(page.Items, e)
	}
	return page, rows.Err()
}
