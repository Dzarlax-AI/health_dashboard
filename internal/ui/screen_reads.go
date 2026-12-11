package ui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
	"health-receiver/internal/storage"
)

// Shared reads for server-driven screens.
//
// Each function returns the value the released route serves, without the
// effects the route keeps at its own entry point: no readiness-score save, no
// AI regeneration, no insight receipt, no held-energy write. The released
// handlers call the same code, so a screen and the old route cannot drift.

// finishBriefing is the post-processing the briefing route applies to the raw
// briefing: sleep comparison, explanation keys, the published energy value of a
// held bank, the sleep tile, the verdict of the insight_day revision and the
// cached AI insight. It starts no AI work; the route decides what to do when
// AIInsight stays empty. The effects follow the handle: on db.ReadOnlyView() the
// insight revision is resolved without recording its receipt and the held-energy
// guidance without journaling.
func (h *Handler) finishBriefing(ctx context.Context, db *storage.DB, schema string, resp *health.BriefingResponse, lang string) {
	today := db.TodayContext(ctx)
	resp.SleepDurationComparison = db.GetSleepDurationComparison(ctx, today)
	if resp.SleepDurationComparison != nil {
		resp.SleepDurationComparison.ExplanationKey = health.SleepDurationExplanationKey
	}
	if resp.EnergyBank != nil {
		resp.EnergyBank.ExplanationKey = explain.KeyEnergy
		// A held bank shows the value published for its value_date.
		if err := db.ApplyHeldEnergyValue(ctx, resp, lang); err != nil {
			log.Printf("[ENERGY] held value (date=%s): %v", resp.Date, err)
		}
	}
	if resp.SleepQuality != nil && resp.SleepQuality.Confidence != health.SleepQualityConfidenceMissing {
		resp.SleepQuality.ExplanationKey = explain.KeySleepScore
	}
	resp.SleepTile = h.sleepTile(ctx, db, resp)
	h.applyInsightVerdict(ctx, db, schema, resp, lang)
	resp.AIInsight = db.GetAIInsightCombined(today, lang)
}

// BriefingReadOnly is the briefing exactly as /api/health-briefing serves it,
// without the effects of that route: the cold-cache readiness save, the insight
// receipt and the AI regeneration. The AI insight is the cached text only.
func (h *Handler) BriefingReadOnly(ctx context.Context, db *storage.DB, schema, lang string) (*health.BriefingResponse, error) {
	db = db.ReadOnlyView()
	resp, err := db.GetHealthBriefing(lang)
	if err != nil {
		return nil, err
	}
	if resp != nil {
		h.finishBriefing(ctx, db, schema, resp, lang)
	}
	return resp, nil
}

// todayInsightsError is a failed Today read with the status the route serves.
type todayInsightsError struct {
	Status int
	Msg    string
}

func (e *todayInsightsError) Error() string { return e.Msg }

// buildTodayInsights is the body of /api/today-insights. With readOnly the
// snapshot and the view are the same, but no receipt is written for the
// revision. The released route passes false: a fallback revision queues its
// receipt there on purpose, because the receipt is what starts generation.
func (h *Handler) buildTodayInsights(ctx context.Context, db *storage.DB, schema, lang string, now time.Time, readOnly bool) (clientapi.TodayInsightsResponse, error) {
	if readOnly {
		db = db.ReadOnlyView()
	}
	snapshot, briefing, err := db.BuildTodayInsight(ctx, lang, now)
	if snapshot == nil || briefing == nil {
		if err != nil {
			return clientapi.TodayInsightsResponse{}, &todayInsightsError{Status: http.StatusInternalServerError, Msg: err.Error()}
		}
		return clientapi.TodayInsightsResponse{}, &todayInsightsError{Status: http.StatusServiceUnavailable, Msg: "today insight snapshot unavailable"}
	}
	if snapshot.Date != db.TodayContext(ctx) {
		// Do not relabel yesterday's latest sample as Today. The client can
		// retain its last factual response and retry after ingestion catches up.
		return clientapi.TodayInsightsResponse{}, &todayInsightsError{Status: http.StatusServiceUnavailable, Msg: "today insight data unavailable"}
	}
	// fresh is true only on a confirmed exact publication; any lookup error
	// keeps the factual response and reports it as not fresh.
	fresh := false
	resp := clientapi.TodayInsightsResponse{DailyInsightSnapshot: snapshot}
	v, rev, viewErr := db.InsightDayView(ctx, briefing, lang, now, db.MorningClockAtContext(ctx, h.mgr.NotifyDefaultsFor(schema), now))
	if viewErr != nil {
		log.Printf("today insights: insight_day: %v", viewErr)
	}
	if v != nil && v.Verdict != nil {
		fresh = rev.Fresh()
		resp.Verdict, resp.Monitor, resp.Findings, resp.Lines, resp.Evening = v.Verdict, v.Monitor, v.Findings, v.Lines, v.Evening
		if !readOnly && rev != nil && rev.Source == insight.SourceFallback {
			if err := db.EnsureInsightReceipt(ctx, briefing); err != nil {
				log.Printf("today insights: queue insight_day receipt: %v", err)
			}
		}
	}
	resp.Generation = clientapi.TodayInsightsGeneration{
		State: storage.DailyInsightStateDisabled, NarrativeMode: storage.TodayInsightsB1NarrativeModeDisabled,
		FreshForSnapshot: fresh, Slots: disabledTodayInsightNarrativeSlots(fresh),
	}
	// A valid AI phrasing of this exact revision (flag off by default). No
	// text, for any reason, leaves ai_insight out and the state disabled.
	if phrased := db.ReadInsightPhrasing(ctx, v, rev, lang); phrased != nil && resp.DailyInsightSnapshot != nil {
		resp.DailyInsightSnapshot.AIInsight = storage.PhrasingAIInsight(phrased.Output, snapshot.Date, phrased.At)
		resp.Generation.State = storage.DailyInsightStateReady
	}
	return resp, nil
}

// TodayInsightsReadOnly is the /api/today-insights response without the receipt
// the route queues for a fallback revision. A failure is a *todayInsightsError
// carrying the status the route would answer.
func (h *Handler) TodayInsightsReadOnly(ctx context.Context, db *storage.DB, schema, lang string, now time.Time) (clientapi.TodayInsightsResponse, error) {
	return h.buildTodayInsights(ctx, db, schema, lang, now, true)
}

// readinessSummaryError marks a failure of the change summary, which the route
// answers as a plain 500 (a deadline there is not "history busy").
type readinessSummaryError struct{ error }

func (e *readinessSummaryError) Unwrap() error { return e.error }

// readReadinessResponse is the body of /api/readiness-history: the scored
// points, their provenance and the change over the window. With readOnly a cold
// cache does not start the background readiness save.
func readReadinessResponse(ctx context.Context, db *storage.DB, days int, readOnly bool) (clientapi.ReadinessHistoryResponse, error) {
	if readOnly {
		db = db.ReadOnlyView()
	}
	pts, provenance, err := db.GetReadinessHistoryWithProvenance(ctx, days)
	if err != nil {
		return clientapi.ReadinessHistoryResponse{}, err
	}
	if pts == nil {
		pts = []health.ReadinessPoint{}
	}
	var change *clientapi.ReadinessChange
	if len(pts) >= 2 {
		series := make([]storage.DataPoint, 0, len(pts))
		for _, p := range pts {
			series = append(series, storage.DataPoint{Date: p.Date, Qty: float64(p.Score)})
		}
		sums, serr := db.SummarizeSeries(ctx, map[string][]storage.DataPoint{storage.SeriesSummaryGroupAll: series})
		if serr != nil {
			return clientapi.ReadinessHistoryResponse{}, &readinessSummaryError{serr}
		}
		all, ok := sums[storage.SeriesSummaryGroupAll]
		change = clientapi.ReadinessChangeFromSeries(all, ok)
	}
	return clientapi.ReadinessHistoryResponse{Points: pts, Provenance: provenance, Change: change}, nil
}

// ReadinessResponseReadOnly is the /api/readiness-history response (points,
// provenance and ReadinessChange) for the last days days, without the
// background save a cold cache starts on the route.
func ReadinessResponseReadOnly(ctx context.Context, db *storage.DB, days int) (clientapi.ReadinessHistoryResponse, error) {
	return readReadinessResponse(ctx, db, days, true)
}

// resolveQuantityAggregation is the aggregation of a view=quantity request: the
// metric's own aggregation when none is asked for (or the same one), or the
// MIN / MAX observation extremum of each bucket. ok is false for any other.
func resolveQuantityAggregation(metric, agg string, legacy bool) (string, bool) {
	effective := storage.CurrentMetricAggregation(metric, "")
	if legacy {
		effective = storage.LegacyMetricQuantityAggregation(metric)
	}
	switch agg {
	case "", effective:
		return effective, true
	case "MIN", "MAX":
		// Select the actual observation extremum from each bucket.
		return agg, true
	}
	return "", false
}

// readMetricQuantities is the body of /api/metrics/data?view=quantity once the
// request is validated: the same points, provenance and axis bounds.
func readMetricQuantities(ctx context.Context, db *storage.DB, metric, from, to, bucket, agg string, legacy bool) (clientapi.MetricQuantityResponse, error) {
	points, provenance, err := db.MetricQuantitiesForContractWithProvenance(ctx, metric, from, to, bucket, agg, legacy)
	if err != nil {
		return clientapi.MetricQuantityResponse{}, err
	}
	if points == nil {
		points = []storage.MetricQuantityPoint{}
	}
	axisMin, axisMax := metricAxisPtrs(metric)
	return clientapi.MetricQuantityResponse{Metric: metric, Bucket: bucket, Agg: agg, Points: points, Provenance: provenance, From: from, To: to, AxisMin: axisMin, AxisMax: axisMax}, nil
}

// ErrMetricDayQuantitiesInput marks a request MetricDayQuantities rejects:
// a missing metric, a from..to that is not an ascending YYYY-MM-DD range, or an
// aggregation the metric does not allow.
var ErrMetricDayQuantitiesInput = errors.New("invalid metric day quantities request")

// MetricDayQuantities is /api/metrics/data?metric=&bucket=day&view=quantity for
// the current metric contract over from..to (tenant-local YYYY-MM-DD,
// inclusive): the same points, provenance and axis bounds as the route. agg ""
// is the metric's own aggregation; MIN and MAX select the observed extremum.
// The quantity view carries no summary; a caller that wants one summarizes the
// points with db.SummarizeSeries, as the route does for the full view.
func MetricDayQuantities(ctx context.Context, db *storage.DB, metric, from, to, agg string) (clientapi.MetricQuantityResponse, error) {
	if metric == "" || !validMetricStart(from, to, false) {
		return clientapi.MetricQuantityResponse{}, fmt.Errorf("%w: metric %q from %q to %q", ErrMetricDayQuantitiesInput, metric, from, to)
	}
	if _, err := time.Parse(time.DateOnly, to); err != nil {
		return clientapi.MetricQuantityResponse{}, fmt.Errorf("%w: to %q", ErrMetricDayQuantitiesInput, to)
	}
	resolved, ok := resolveQuantityAggregation(metric, agg, false)
	if !ok {
		return clientapi.MetricQuantityResponse{}, fmt.Errorf("%w: agg %q", ErrMetricDayQuantitiesInput, agg)
	}
	return readMetricQuantities(ctx, db.ReadOnlyView(), metric, from, to, "day", resolved, false)
}
