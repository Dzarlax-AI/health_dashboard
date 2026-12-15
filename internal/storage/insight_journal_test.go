package storage

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"health-receiver/internal/ai"
)

func enableTestJournal(t *testing.T, db *DB) {
	old := db.journalAccess.Load()
	db.ConfigureInsightJournal("owner", func(context.Context) bool { return true })
	t.Cleanup(func() { db.journalAccess.Store(old) })
}

func TestInsightJournalRetentionAndCursor(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	if _, j := db.journalContext(ctx, "2026-12-10", "en", "energy", ""); j != nil {
		t.Fatal("recording enabled by default")
	}
	enableTestJournal(t, db)
	if _, err := db.InsightJournal(ctx, "other", InsightJournalQuery{}); !errors.Is(err, ErrJournalForbidden) {
		t.Fatal("unbound profile was readable")
	}
	now := time.Now().UTC()
	for i := 0; i < 22; i++ {
		_, j := db.journalContext(ctx, "2026-12-10", "en", "energy", "")
		when := now
		if i == 21 {
			when = now.Add(-90 * 24 * time.Hour)
		}
		j.record(ai.JournalAttempt{Number: 1, StartedAt: when, Reason: "ready", Text: "private"})
		j.publication(i != 2, nil)
	}
	read := func(q InsightJournalQuery) InsightJournalPage {
		t.Helper()
		page, err := db.InsightJournal(ctx, "owner", q)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	a := read(InsightJournalQuery{})
	if len(a.Items) != 20 || a.NextCursor == "" {
		t.Fatal("first page", len(a.Items))
	}
	// Removing the boundary run must not hide the remaining older page.
	if _, err := db.pool.Exec(ctx, "UPDATE ai_insight_attempts SET started_at=now()-interval '91 days' WHERE run_id=$1", a.NextCursor); err != nil {
		t.Fatal(err)
	}
	b := read(InsightJournalQuery{Cursor: a.NextCursor})
	if len(b.Items) != 1 || b.NextCursor != "" {
		t.Fatal("last page", len(b.Items))
	}
	for _, row := range a.Items {
		if row.ID == b.Items[0].ID {
			t.Fatal("duplicate cursor result")
		}
	}
	if len(read(InsightJournalQuery{Outcome: "superseded", From: "2026-12-10", To: "2026-12-10"}).Items) != 1 || len(read(InsightJournalQuery{Slot: "sleep"}).Items) != 0 {
		t.Fatal("filter mismatch")
	}
	db.journalAccess.Store(nil)
	if err := db.purgeInsightJournal(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, "SELECT count(*) FROM ai_insight_attempts").Scan(&n); err != nil || n != 20 {
		t.Fatal(n, err)
	}
}

func TestInsightJournalConcurrentRunsAndInterruptedAttempt(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	enableTestJournal(t, db)
	ctx := t.Context()
	var workers sync.WaitGroup
	for i := range 2 {
		workers.Go(func() {
			_, run := db.journalContext(ctx, "2026-12-15", "ru", "overall", "")
			a := ai.JournalAttempt{Number: 1, StartedAt: time.Now(), Reason: "ready", Text: "accepted"}
			run.record(a)
			run.publication(i == 0, nil)
			// A duplicate recording cannot turn a terminal row back into pending.
			run.record(a)
		})
	}
	workers.Wait()
	_, partial := db.journalContext(ctx, "2026-12-15", "ru", "overall", "")
	partial.write(ai.JournalAttempt{Number: 1, StartedAt: time.Now(), Reason: "started"}, "pending")
	page, err := db.InsightJournal(ctx, "owner", InsightJournalQuery{})
	if err != nil || len(page.Items) != 3 {
		t.Fatal("attempts missing", err)
	}
	counts := map[string]int{}
	for _, entry := range page.Items {
		counts[entry.Outcome]++
	}
	if counts["saved"] != 1 || counts["pending"] != 1 || counts["superseded"] != 1 {
		t.Fatal(counts)
	}
}
