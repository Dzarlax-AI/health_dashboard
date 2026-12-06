package storage

import (
	"encoding/json"
	"strings"
	"time"

	"health-receiver/internal/health"
)

// AIInsightMorningCutoffHour is the tenant-local hour after which an AI
// insight slot that already succeeded today is not regenerated. Morning data
// keeps arriving until about this time; afterwards every new heart-rate or
// step sync would otherwise produce a fresh provider call until midnight.
const AIInsightMorningCutoffHour = 12

// aiInsightSlotFrozen is the pure decision: once the morning is over, a slot
// with an accepted insight for the same local date keeps that insight for the
// rest of the day. Before the cutoff, or without a success today, generation
// (and the existing failure backoff) proceeds as before.
func aiInsightSlotFrozen(localNow time.Time, today, lastGoodDate string) bool {
	return today != "" && lastGoodDate == today && localNow.Hour() >= AIInsightMorningCutoffHour
}

// AIInsightSlotFrozenForDay reports whether the slot already has today's
// accepted insight and the morning cutoff has passed. Read errors fail open
// to the previous behaviour (generation allowed).
func (s *DB) AIInsightSlotFrozenForDay(date, lang, slot string) bool {
	localNow := s.dailyInsightNow().In(s.reportTZLocation())
	if localNow.Hour() < AIInsightMorningCutoffHour || date != localNow.Format("2006-01-02") {
		return false
	}
	raw, err := s.GetSettingStrict(lastGoodAIKey(lang, slot))
	if err != nil || raw == "" {
		return false
	}
	var entry LastGoodAIInsight
	if json.Unmarshal([]byte(raw), &entry) != nil || entry.Version != health.AIInsightVersion ||
		entry.Lang != lang || entry.Slot != slot || entry.Insight == nil || strings.TrimSpace(entry.Insight.Text) == "" {
		return false
	}
	return aiInsightSlotFrozen(localNow, date, entry.Date)
}
