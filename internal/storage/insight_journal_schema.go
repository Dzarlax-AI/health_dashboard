package storage

import "context"

// Only offline provisioning and fleet migrations may install journal objects.
func (s *DB) ensureInsightJournalSchema(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS ai_insight_attempts (
			id UUID PRIMARY KEY,
			run_id UUID NOT NULL,
			number INTEGER NOT NULL,
			started_at TIMESTAMPTZ NOT NULL,
			date TEXT NOT NULL,
			lang TEXT NOT NULL,
			slot TEXT NOT NULL,
			workout_id TEXT NOT NULL DEFAULT '',
			outcome TEXT NOT NULL,
			reason TEXT NOT NULL,
			payload JSONB NOT NULL,
			UNIQUE (run_id, number)
		);
		CREATE INDEX IF NOT EXISTS idx_ai_insight_attempts_started
			ON ai_insight_attempts (started_at, id)`)
	return err
}
