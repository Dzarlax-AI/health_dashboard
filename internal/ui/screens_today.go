package ui

import (
	"context"
	"errors"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

func (h *Handler) composeTodayScreen(ctx context.Context, db *storage.DB, schema, lang string, _ int, _ map[string]string) (clientapi.ScreenView, error) {
	now := time.Now()
	briefing, briefingErr := h.ScreenBriefing(ctx, db, schema, lang)
	insights, insightsErr := h.ScreenTodayInsights(ctx, db, schema, lang, now)
	if briefing == nil && briefingErr == nil {
		briefingErr = errors.New("today briefing unavailable")
	}
	if err := errors.Join(briefingErr, insightsErr); err != nil {
		return clientapi.ScreenView{}, err
	}
	return screens.BuildToday(screens.TodayInput{Lang: lang, GeneratedAt: now, Briefing: *briefing, Insights: insights}), nil
}
