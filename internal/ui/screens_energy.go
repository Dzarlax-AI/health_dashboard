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
	signals, err := db.GridLatestDaySignals(ctx)
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	now := time.Now()
	view := screens.BuildEnergy(screens.EnergyInput{
		Briefing: briefing, Signals: signals, History: history, Lang: lang, Days: days, Catalog: catalog,
		WindowEnd: to, GeneratedAt: now,
	})
	if catalog >= clientapi.ScreenCatalogV8 {
		if briefing.Date == to && view.Date == to {
			attachEnergyDetail(&view, briefing)
		}
		tz := db.GetNotifyConfig(storage.NotifyConfig{}).Timezone
		loc, lerr := time.LoadLocation(tz)
		if tz == "" || lerr != nil {
			loc = time.UTC
		}
		if end, err := time.Parse(time.DateOnly, to); err == nil {
			hours, err := db.GridEnergyHours(ctx, end.AddDate(0, 0, -2).Format(time.DateOnly), to)
			if err != nil {
				return clientapi.ScreenView{}, err
			}
			view.Timeline = energyTimeline(to, lang, hours, liveEnergyPoint(briefing, to), now, loc)
		}
		if catalog >= clientapi.ScreenCatalogV9 {
			view.Panels = presentLoadPanels(signals, lang)
		}
	}
	filterLoadCards(&view, view.Panels)
	return view, nil
}
