package ui

import (
	"context"
	"errors"
	"sync"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

func (h *Handler) composeTodayScreen(ctx context.Context, db *storage.DB, schema, lang string, catalog int, _ map[string]string) (clientapi.ScreenView, error) {
	now := time.Now()
	// The two reads are independent and the native client already issues
	// them concurrently; running them in parallel keeps their side effects
	// and halves the screen's latency.
	var (
		briefing    *health.BriefingResponse
		briefingErr error
		wg          sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		briefing, briefingErr = h.ScreenBriefing(ctx, db, schema, lang)
	}()
	insights, insightsErr := h.ScreenTodayInsights(ctx, db, schema, lang, now)
	wg.Wait()
	if briefing == nil && briefingErr == nil {
		briefingErr = errors.New("today briefing unavailable")
	}
	if err := errors.Join(briefingErr, insightsErr); err != nil {
		return clientapi.ScreenView{}, err
	}
	return screens.BuildToday(screens.TodayInput{Catalog: catalog, Lang: lang, GeneratedAt: now, Briefing: *briefing, Insights: insights}), nil
}
