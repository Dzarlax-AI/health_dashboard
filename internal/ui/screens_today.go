package ui

import (
	"cmp"
	"context"
	"errors"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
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
	b := resp.Briefing
	activity, err := widgetActivity(ctx, db, cmp.Or(b.Today, b.Date))
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	return screens.BuildWidget(screens.TodayInput{Catalog: catalog, Lang: lang, GeneratedAt: now, Briefing: *b, Insights: resp}, activity), nil
}

// widgetActivity reads the newest daily sums from the reader of the metric
// screens, so the widget shows the number the person finds there.
func widgetActivity(ctx context.Context, db *storage.DB, today string) (screens.WidgetActivity, error) {
	var out screens.WidgetActivity
	day, err := time.Parse(time.DateOnly, today)
	if err != nil {
		return out, err
	}
	from := day.AddDate(0, 0, -30).Format(time.DateOnly)
	latest := func(metric string) (*health.DatedValue, error) {
		rows, err := db.MetricDataForContractContext(ctx, metric, from, today+" 23:59:59", "day", "SUM", false)
		if err != nil {
			return nil, err
		}
		var last *health.DatedValue
		for _, p := range rows {
			if len(p.Date) >= 10 && p.Date[:10] >= from && p.Date[:10] <= today && (last == nil || p.Date[:10] > last.Date) {
				last = &health.DatedValue{Value: p.Qty, Date: p.Date[:10]}
			}
		}
		return last, nil
	}
	if out.Steps, err = latest("step_count"); err != nil {
		return out, err
	}
	out.ExerciseMinutes, err = latest("apple_exercise_time")
	return out, err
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
