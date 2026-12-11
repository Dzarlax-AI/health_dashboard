package ui

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

func trendsParams(q url.Values) map[string]string {
	days := q.Get("days")
	if !slices.Contains(clientapi.ScreenNavigationTargets["trends"].Params["days"], days) {
		days = "30"
	}
	return map[string]string{"days": days}
}

func (h *Handler) composeTrendsScreen(ctx context.Context, db *storage.DB, schema, lang string, _ int, params map[string]string) (clientapi.ScreenView, error) {
	days, err := strconv.Atoi(params["days"])
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	history, historyErr := ScreenReadinessResponse(ctx, db, days)
	briefing, briefingErr := h.ScreenBriefing(ctx, db, schema, lang)
	if err := errors.Join(historyErr, briefingErr); err != nil {
		return clientapi.ScreenView{}, err
	}
	if briefing == nil {
		return clientapi.ScreenView{}, errors.New("missing trends briefing")
	}
	return screens.BuildTrends(screens.TrendsInput{
		Lang: lang, GeneratedAt: time.Now(), Days: days,
		History: history, Briefing: briefing, Sections: localizedSectionCatalogue(lang),
	}), nil
}
