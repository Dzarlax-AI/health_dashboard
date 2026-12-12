package ui

import (
	"context"
	"net/url"
	"strconv"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

func energyScreenParams(q url.Values) map[string]string {
	days := q.Get("days")
	switch days {
	case "7", "14", "30":
	default:
		days = "14"
	}
	return map[string]string{"days": days}
}

func (h *Handler) composeEnergyScreen(ctx context.Context, db *storage.DB, schema, lang string, catalog int, params map[string]string) (clientapi.ScreenView, error) {
	// ScreenBriefing applies ResolvePublishedEnergy strictly before returning.
	briefing, err := h.ScreenBriefing(ctx, db, schema, lang)
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	days, err := strconv.Atoi(params["days"])
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	from, to := db.EnergyHistoryWindowFor(ctx, days)
	history, err := db.EnergyHistoryCalendar(ctx, from, to)
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	return screens.BuildEnergy(screens.EnergyInput{
		Briefing: briefing, History: history, Lang: lang, Days: days, Catalog: catalog,
		WindowEnd: to, GeneratedAt: time.Now(),
	}), nil
}
