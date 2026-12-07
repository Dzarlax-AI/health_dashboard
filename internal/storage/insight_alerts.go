package storage

import (
	"context"
	"log"
	"time"

	"health-receiver/internal/health"
)

// AttachInsightAlerts gives a briefing the alerts of the insight_day revision
// of its day: the week-shift findings of breathing and wrist temperature
// (decision D2; the former Go alerts). Callers that already resolve the view
// (the briefing endpoint, the reports) set b.Alerts from it directly. Without
// a revision the briefing keeps no alerts.
func (s *DB) AttachInsightAlerts(ctx context.Context, b *health.BriefingResponse, lang string, now time.Time) {
	if b == nil || b.DailyDecision == nil {
		return
	}
	// The morning clock only chooses the verdict text; the alerts do not read it.
	view, _, err := s.InsightDayView(ctx, b, lang, now, MorningClock{})
	if err != nil {
		log.Printf("insight alerts: %v", err)
	}
	if view != nil {
		b.Alerts = view.Alerts()
	}
}
