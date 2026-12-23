package ui

import (
	"context"
	"errors"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

func (h *Handler) composeTodayScreen(ctx context.Context, db *storage.DB, schema, lang string, catalog int, _ map[string]string) (clientapi.ScreenView, error) {
	now := time.Now()
	resp, err := h.readTodayBundle(ctx, db, schema, lang, now, true)
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	return todayScreenFromBundle(resp, lang, now, catalog), nil
}

// composeWidgetScreen reads the same capture as Today, so the widget and the
// screen it opens cannot disagree.
func (h *Handler) composeWidgetScreen(ctx context.Context, db *storage.DB, schema, lang string, catalog int, _ map[string]string) (clientapi.ScreenView, error) {
	now := time.Now()
	resp, err := h.readTodayBundle(ctx, db, schema, lang, now, true)
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	return screens.BuildWidget(screens.TodayInput{Catalog: catalog, Lang: lang, GeneratedAt: now, Briefing: *resp.Briefing, Insights: resp}), nil
}

func todayScreenFromBundle(resp clientapi.TodayInsightsResponse, lang string, now time.Time, catalog int) clientapi.ScreenView {
	return screens.BuildToday(screens.TodayInput{Catalog: catalog, Lang: lang, GeneratedAt: now, Briefing: *resp.Briefing, Insights: resp})
}

// One request-local capture for the rings, evidence and verdict. Never share
// mutable presentation state across requests or profiles.
func (h *Handler) readTodayBundle(ctx context.Context, db *storage.DB, schema, lang string, now time.Time, strict bool) (clientapi.TodayInsightsResponse, error) {
	// Asked before the capture: a pass that ends during the read left it old.
	updating := db.LiveRefreshPending(time.Now(), true)
	b, err := readBriefingCapture(ctx, db, lang, strict)
	if err != nil {
		return clientapi.TodayInsightsResponse{}, err
	}
	if b == nil {
		return clientapi.TodayInsightsResponse{}, errors.New("today briefing unavailable")
	}
	return h.buildTodayInsights(ctx, db, schema, lang, now, strict, b, updating)
}
