package ui

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

func sectionScreenParams(q url.Values) map[string]string {
	params := map[string]string{"section": "recovery", "days": "30"}
	for name, allowed := range clientapi.ScreenNavigationTargets[clientapi.ScreenKeySection].Params {
		if value := q.Get(name); slices.Contains(allowed, value) {
			params[name] = value
		}
	}
	return params
}

func (h *Handler) composeSectionScreen(ctx context.Context, db *storage.DB, schema, lang string, catalog int, params map[string]string) (clientapi.ScreenView, error) {
	page, err := ReadSectionPage(ctx, params["section"], lang, db)
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	days, _ := strconv.Atoi(params["days"])
	// Metrics resolve days with the metric timezone resolver. Sleep nights
	// use the notification timezone defaults, just like /api/sleep/nights.
	var from, to string
	if page.SectionKey == "sleep" {
		from, to = operationalContractWindow(h, db, schema, days)
	} else {
		from, to = db.EnergyHistoryWindowFor(ctx, days)
	}
	in := screens.SectionInput{Page: sectionResponse(page), Lang: lang, Days: days, GeneratedAt: time.Now(), Quantities: map[string]clientapi.MetricQuantityResponse{}}
	// The native overview also reads the briefing for every domain. The section
	// page and chart series are required; the overview is best effort.
	in.Briefing, _ = h.ScreenBriefing(ctx, db, schema, lang)
	for _, chart := range page.Charts {
		switch {
		case chart.Virtual:
			in.Readiness, err = ScreenReadinessResponse(ctx, db, days)
		case chart.Stacked:
			series, readErr := readSleepNightSeries(ctx, db, from, to, false)
			if readErr != nil {
				return clientapi.ScreenView{}, readErr
			}
			in.Nights = clientapi.NewSleepNightsResponse(from, to, series).Nights
		default:
			in.Quantities[chart.Metric], err = MetricDayQuantities(ctx, db, chart.Metric, from, to, chart.Agg)
		}
		if err != nil {
			return clientapi.ScreenView{}, err
		}
	}
	var panels []explain.ExplanationView
	if catalog >= clientapi.ScreenCatalogV9 {
		switch page.SectionKey {
		case "activity":
			if day, parseErr := time.Parse(time.DateOnly, to); parseErr == nil {
				steps, hour, _ := db.StepActivityComparisonWindow(ctx, day)
				panels = activityPanels(&in, steps, hour, to)
			}
		case "cardio":
			panels = h.cardioPanels(ctx, db, &in, to)
		}
	}
	view := screens.BuildSection(in)
	view.Panels = panels
	if catalog >= clientapi.ScreenCatalogV8 && page.SectionKey == "recovery" {
		attachRecoveryDetail(&view, in.Briefing)
	}
	if catalog >= clientapi.ScreenCatalogV5 && page.SectionKey == "activity" {
		view.Workouts = h.activityWorkouts(ctx, db, schema, lang, days)
	}
	return view, nil
}

func (h *Handler) activityWorkouts(ctx context.Context, db *storage.DB, schema, lang string, days int) *health.WorkoutFeed {
	feed, err := db.ActivityWorkouts(ctx, lang, days, time.Now(), db.GetAIConfig(h.mgr.AIDefaultsFor(ctx, schema)))
	if err != nil {
		return nil
	}
	return feed
}
