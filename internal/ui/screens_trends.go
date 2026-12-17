package ui

import (
	"context"
	"errors"
	"log"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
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

func (h *Handler) composeTrendsScreen(ctx context.Context, db *storage.DB, schema, lang string, catalog int, params map[string]string) (clientapi.ScreenView, error) {
	days, err := strconv.Atoi(params["days"])
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	if catalog >= clientapi.ScreenCatalogV2 {
		return h.composeTrendsOverview(ctx, db, schema, lang, catalog, days)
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

// composeTrendsOverview reads two equal periods before today plus today
// (2*days+1 days of readiness and sleep), compares the completed periods in
// dbt and leaves today to the stat and charts.
func (h *Handler) composeTrendsOverview(ctx context.Context, db *storage.DB, schema, lang string, catalog, days int) (clientapi.ScreenView, error) {
	today := tenantLocalToday(h, db, schema)
	to, err := time.Parse(time.DateOnly, today)
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	endDay := to.AddDate(0, 0, -1).Format(time.DateOnly)
	from := to.AddDate(0, 0, -2*days).Format(time.DateOnly)

	var (
		wg                                sync.WaitGroup
		history                           clientapi.ReadinessHistoryResponse
		series                            clientapi.SleepNightMetricSeries
		historyErr, sleepErr, briefingErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		history, historyErr = ScreenReadinessResponse(ctx, db, 2*days+1)
	}()
	go func() {
		defer wg.Done()
		series, sleepErr = readSleepNightSeries(ctx, db, from, today, false)
	}()
	briefing, briefingErr := h.ScreenBriefing(ctx, db, schema, lang)
	wg.Wait()
	if err := errors.Join(historyErr, sleepErr, briefingErr); err != nil {
		return clientapi.ScreenView{}, err
	}
	if briefing == nil {
		return clientapi.ScreenView{}, errors.New("missing trends briefing")
	}
	nights := clientapi.NewSleepNightsResponse(from, today, series).Nights
	points := trendsActivityPoints(ctx, db, from, endDay)
	for _, p := range health.ScoredReadinessPoints(history.Points) {
		points = append(points, storage.TrendPeriodPoint{Metric: "readiness", Date: p.Date, Value: float64(p.Score)})
	}
	for _, n := range nights {
		if n.AsleepHours != nil {
			points = append(points, storage.TrendPeriodPoint{Metric: "sleep_duration", Date: n.Date, Value: *n.AsleepHours})
		}
	}
	compare, err := db.TrendPeriodCompare(ctx, endDay, days, dbtmetrics.Presentation().TrendsPolicy, points)
	if err != nil {
		return clientapi.ScreenView{}, err
	}
	return screens.BuildTrends(screens.TrendsInput{
		Lang: lang, GeneratedAt: time.Now(), Days: days, Catalog: catalog, Overview: true,
		History: history, Briefing: briefing, Sections: localizedSectionCatalogue(lang),
		Compare: compare, Nights: nights,
	}), nil
}

// trendsSignalPoints turns the grid day signals into the "load" (LoadPct) and
// "day_stress" series. Day stress counts only when the day state is the rest
// index; every other day is a gap. A day without a value has no point, never 0.
func trendsSignalPoints(signals []health.DaySignals, err error) []storage.TrendPeriodPoint {
	if err != nil {
		log.Printf("[TRENDS] load/stress series: %v", err)
		return nil
	}
	var out []storage.TrendPeriodPoint
	for _, d := range signals {
		date := d.Date[:min(10, len(d.Date))]
		if d.LoadPct != nil {
			out = append(out, storage.TrendPeriodPoint{Metric: "load", Date: date, Value: *d.LoadPct})
		}
		if d.DayStress != nil && d.StressState == storage.StressStateIndex {
			out = append(out, storage.TrendPeriodPoint{Metric: "day_stress", Date: date, Value: *d.DayStress})
		}
	}
	return out
}

// trendsActivityPoints reads the completed-day energy, steps and exercise
// series for the comparison. Energy is the end-of-day bank from the unified
// grid (EnergyHistoryCalendar), the same moment of every day; load and day
// stress come from the grid day signals; steps and exercise are daily sums from the
// canonical daily readers. A series that fails to read is left out and the
// comparison reports it as insufficient: one missing series never empties
// the screen.
func trendsActivityPoints(ctx context.Context, db *storage.DB, from, to string) []storage.TrendPeriodPoint {
	var (
		wg               sync.WaitGroup
		energy           []storage.EnergyHistoryDay
		steps, exercise  []storage.DataPoint
		signals          []health.DaySignals
		eErr, sErr, xErr error
		gErr             error
	)
	wg.Add(4)
	go func() { defer wg.Done(); signals, gErr = db.GridDaySignals(ctx, from, to) }()
	go func() { defer wg.Done(); energy, eErr = db.EnergyHistoryCalendar(ctx, from, to) }()
	go func() {
		defer wg.Done()
		steps, sErr = db.MetricDataForContractContext(ctx, "step_count", from, to+" 23:59:59", "day", "SUM", false)
	}()
	go func() {
		defer wg.Done()
		exercise, xErr = db.MetricDataForContractContext(ctx, "apple_exercise_time", from, to+" 23:59:59", "day", "SUM", false)
	}()
	wg.Wait()
	var out []storage.TrendPeriodPoint
	if eErr != nil {
		log.Printf("[TRENDS] energy series: %v", eErr)
	}
	for _, d := range energy {
		if d.CurrentEOD != nil {
			out = append(out, storage.TrendPeriodPoint{Metric: "energy", Date: d.Date[:min(10, len(d.Date))], Value: float64(*d.CurrentEOD)})
		}
	}
	out = append(out, trendsSignalPoints(signals, gErr)...)
	for _, s := range []struct {
		metric string
		rows   []storage.DataPoint
		err    error
	}{{"steps", steps, sErr}, {"exercise", exercise, xErr}} {
		if s.err != nil {
			log.Printf("[TRENDS] %s series: %v", s.metric, s.err)
			continue
		}
		for _, p := range s.rows {
			if len(p.Date) >= 10 && p.Date[:10] >= from && p.Date[:10] <= to {
				out = append(out, storage.TrendPeriodPoint{Metric: s.metric, Date: p.Date[:10], Value: p.Qty})
			}
		}
	}
	return out
}
