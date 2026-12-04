package storage

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"health-receiver/internal/health"
)

// EnsureAIBriefingsTable creates the ai_briefings table if it doesn't exist
// and adds any columns introduced in later versions. Safe to call on every startup.
func (s *DB) EnsureAIBriefingsTable() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.EnsureAIBriefingsTableContext(ctx); err != nil {
		log.Printf("EnsureAIBriefingsTable: %v", err)
	}
}

func (s *DB) EnsureAIBriefingsTableContext(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS ai_briefings (
			date            TEXT PRIMARY KEY,
			insight         TEXT NOT NULL,
			created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			sent_at         TIMESTAMPTZ,
			request_payload JSONB,
			lang            TEXT NOT NULL DEFAULT ''
		)`,
		// Migrate existing tables that predate these columns.
		`ALTER TABLE ai_briefings ADD COLUMN IF NOT EXISTS request_payload JSONB`,
		`ALTER TABLE ai_briefings ADD COLUMN IF NOT EXISTS lang TEXT NOT NULL DEFAULT ''`,
	}
	for _, q := range stmts {
		if _, err := s.pool.Exec(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// SaveAIBriefing stores (or replaces) the AI-generated insight for the given date.
// requestPayload is the raw JSON sent to the AI model — stored for auditing and model comparison.
// lang is the response language (en/ru/sr) — used to invalidate the cache when lang changes.
func (s *DB) SaveAIBriefing(date, insight string, requestPayload []byte, lang string) error {
	ctx, cancel := queryCtx()
	defer cancel()
	_, err := s.pool.Exec(ctx, `
		INSERT INTO ai_briefings (date, insight, created_at, request_payload, lang)
		VALUES ($1, $2, NOW(), $3, $4)
		ON CONFLICT (date) DO UPDATE
			SET insight = excluded.insight,
			    created_at = NOW(),
			    request_payload = excluded.request_payload,
			    lang = excluded.lang
	`, date, insight, json.RawMessage(requestPayload), lang)
	return err
}

// GetAIBriefing returns the stored AI insight for the given date and language, or "" if none.
// If lang is empty, any cached insight is returned regardless of language.
func (s *DB) GetAIBriefing(date, lang string) string {
	ctx, cancel := queryCtx()
	defer cancel()
	var insight string
	s.pool.QueryRow(ctx,
		`SELECT insight FROM ai_briefings WHERE date = $1 AND (lang = '' OR lang = $2)`,
		date, lang).Scan(&insight)
	return insight
}

// HasSentMorningReport returns true when the morning AI report has already been sent today.
//
// Fail-closed: on a database error it reports true ("already sent") so the
// at-most-once send paths do not risk a duplicate. Callers that proceed when
// it is true must use HasSentMorningReportErr instead.
func (s *DB) HasSentMorningReport(date string) bool {
	sent, err := s.HasSentMorningReportErr(date)
	if err != nil {
		log.Printf("HasSentMorningReport %s: %v (treating as sent)", date, err)
		return true
	}
	return sent
}

// HasSentMorningReportErr is HasSentMorningReport with the error returned.
func (s *DB) HasSentMorningReportErr(date string) (bool, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	var exists bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM ai_briefings WHERE date = $1 AND sent_at IS NOT NULL)`,
		date,
	).Scan(&exists)
	return exists, err
}

// HasSettledMorningReport reports whether the morning lane must stop for a date.
// Sent, ambiguous, active (<30s) reserved, and already-attempted reserved
// deliveries stay settled at-most-once. Definitive failures (`failed`) and
// stale (>=30s) zero-attempt reservations backed by an archived report_history
// row remain recoverable so the scheduler can finish delivery after a crash.
//
// Fail-closed like HasSentMorningReport: a database error reports true so the
// lane stops instead of risking a duplicate delivery.
func (s *DB) HasSettledMorningReport(date string) bool {
	settled, err := s.HasSettledMorningReportErr(date)
	if err != nil {
		log.Printf("HasSettledMorningReport %s: %v (treating as settled)", date, err)
		return true
	}
	return settled
}

// HasSettledMorningReportErr is HasSettledMorningReport with the error returned.
func (s *DB) HasSettledMorningReportErr(date string) (bool, error) {
	sent, err := s.HasSentMorningReportErr(date)
	if err != nil || sent {
		return sent, err
	}
	ctx, cancel := queryCtx()
	defer cancel()
	var settled bool
	err = s.pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1
			  FROM notification_deliveries n
			 WHERE n.delivery_key = $1
			   AND (
			     n.status IN ('sent', 'ambiguous')
			     OR (
			       n.status = 'reserved'
			       AND NOT (
			         n.reserved_at <= clock_timestamp() - INTERVAL '30 seconds'
			         AND EXISTS(
			           SELECT 1
			             FROM report_history h
			            WHERE h.delivery_key = n.delivery_key
			         )
			         AND NOT EXISTS(
			           SELECT 1
			             FROM report_delivery_attempts a
			             JOIN report_history h ON h.id = a.report_id
			            WHERE h.delivery_key = n.delivery_key
			              AND (a.lease_token = n.lease_token OR (a.lease_token IS NULL AND a.reserved_at >= n.reserved_at))
			         )
			       )
			     )
			   )
		)`, "report:morning:"+date).Scan(&settled)
	return settled, err
}

// MarkMorningReportSent records that today's morning report was sent.
// Uses upsert so the guard works even when no AI briefing was generated.
func (s *DB) MarkMorningReportSent(date string) error {
	ctx, cancel := queryCtx()
	defer cancel()
	_, err := s.pool.Exec(ctx, `
		INSERT INTO ai_briefings (date, insight, sent_at)
		VALUES ($1, '', NOW())
		ON CONFLICT (date) DO UPDATE SET sent_at = NOW()
	`, date)
	return err
}

// GetTodayStepCount sums the preferred source's contribution in each recorded hour.
func (s *DB) GetTodayStepCount(date string) float64 {
	ctx, cancel := queryCtx()
	defer cancel()
	var steps float64
	s.pool.QueryRow(ctx, "select source_total from ("+stepsOnDateQuery+") totals", date).Scan(&steps)
	return steps
}

// GetRawMetrics fetches a 30-day RawMetrics snapshot for use by the AI briefing.
// Returns nil when there is insufficient data.
//
// Activity metrics (steps, calories, exercise) are capped at yesterday because
// today's values are partial. Sleep metrics are taken from today if available,
// since last night's sleep is already complete by the morning briefing.
func (s *DB) GetRawMetrics() *health.RawMetrics {
	ctx, cancel := queryCtx()
	defer cancel()
	var lastDate *string
	if err := s.pool.QueryRow(ctx, latestBriefingDateSQL).Scan(&lastDate); err != nil || lastDate == nil {
		return nil
	}
	now := time.Now().In(s.reportTZLocation())
	today := now.Format("2006-01-02")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	hasTodayData := *lastDate >= today

	// Cap at yesterday for activity metrics (steps/cal/exercise are partial today).
	activityDate := *lastDate
	if activityDate > yesterday {
		activityDate = yesterday
	}

	data := s.rawMetricsFromDailyScores(activityDate)
	if data == nil {
		data = s.rawMetricsFromPoints(activityDate)
	}
	if len(data.WristTemp) == 0 {
		data.WristTemp = s.fetchDailyMetric("wrist_temperature", activityDate, 30, "AVG")
	}

	// Prepend today's sleep as index [0] — last night is already complete.
	if hasTodayData {
		fresh := s.freshDayFromRaw(today)
		if fresh != nil && fresh.slp != nil && *fresh.slp > 0 {
			prependIfPositive := func(dst *[]float64, v *float64) {
				if v != nil && *v > 0 {
					*dst = append([]float64{*v}, *dst...)
				}
			}
			prependIfPositive(&data.Sleep, fresh.slp)
			prependIfPositive(&data.Deep, fresh.deep)
			prependIfPositive(&data.REM, fresh.rem)
			prependIfPositive(&data.Awake, fresh.awake)
			// Update LastDate to today so the AI knows sleep is from last night.
			data.LastDate = today
		}
	}

	return data
}
