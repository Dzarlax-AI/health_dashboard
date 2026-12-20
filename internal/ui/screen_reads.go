package ui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"time"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
	"health-receiver/internal/storage"
)

// TODO (follow-up, not B1): the strict path still shows what the routes show for
// these reads, which fall back or swallow errors: the current-snapshot lookup,
// non-held verdict bands, AttachLatestValues, the sleep comparison, the sleep
// tile, the AI cache read, the claim evaluation in BuildTodayInsight and the
// InsightDay revision lookups.
//
// Shared reads for server-driven screens.
//
// The released routes and the screens call the same functions, so both paths
// have the same effects (decision-journal capture, the insight_day receipt, the
// readiness save): dbt publishes results per captured input hash, and a read
// without capture would silently fall back to Go. The two paths differ in one
// way only: a route degrades where a read fails (a logged fallback, an empty
// answer), while the screen path (strict) returns the error, so a screen never
// publishes a partial answer over a good one.

// finishBriefing is the post-processing the briefing route applies to the raw
// briefing: sleep comparison, explanation keys, the published energy value of a
// held bank, the sleep tile, the verdict of the insight_day revision and the
// cached AI insight. It starts no AI work; the route decides what to do when
// AIInsight stays empty. With strict (the screen path) a failed read of the held
// energy value or of the insight revision is returned; the route logs it and
// keeps the unadjusted bank or the fallback verdict.
func (h *Handler) finishBriefing(ctx context.Context, db *storage.DB, schema string, resp *health.BriefingResponse, lang string, strict bool, applyVerdict func() error) error {
	var firstErr error
	timings := storage.StageTimingsFrom(ctx)
	today := db.TodayContext(ctx)
	end := timings.Track("sleep_comparison")
	resp.SleepDurationComparison = db.GetSleepDurationComparison(ctx, today)
	end()
	if resp.SleepDurationComparison != nil {
		resp.SleepDurationComparison.ExplanationKey = health.SleepDurationExplanationKey
	}
	if resp.EnergyBank != nil {
		resp.EnergyBank.ExplanationKey = explain.KeyEnergy
		// A held bank shows the value published for its value_date. On the
		// screen path a failure is kept and the route's own (lenient) result
		// stands in, so the steps after it make the decisions the route makes.
		end := timings.Track("held_energy")
		applied := false
		if strict {
			if err := db.ApplyPublishedEnergyStrict(ctx, resp, lang); err != nil {
				firstErr = fmt.Errorf("held energy value (date=%s): %w", resp.Date, err)
			} else {
				applied = true
			}
		}
		if !applied {
			if err := db.ApplyHeldEnergyValue(ctx, resp, lang); err != nil {
				log.Printf("[ENERGY] held value (date=%s): %v", resp.Date, err)
			}
		}
		end()
	}
	if resp.SleepQuality != nil && resp.SleepQuality.Confidence != health.SleepQualityConfidenceMissing {
		resp.SleepQuality.ExplanationKey = explain.KeySleepScore
	}
	end = timings.Track("sleep_tile")
	resp.SleepTile = h.sleepTile(ctx, db, resp)
	end()
	end = timings.Track("insight_day")
	if err := applyVerdict(); err != nil && firstErr == nil {
		firstErr = err
	}
	end()
	end = timings.Track("ai_text")
	blocks, _ := db.ConcludeAIBlocks(ctx, db.GetAIBlocks(today, lang), today, lang, time.Now())
	resp.AIInsight = storage.CombineAIBlocks(blocks)
	end()
	return firstErr
}

func readBriefingCapture(ctx context.Context, db *storage.DB, lang string, strict bool) (*health.BriefingResponse, error) {
	if strict {
		return db.GetHealthBriefingForScreenContext(ctx, lang)
	}
	return db.GetHealthBriefingContext(ctx, lang)
}

// readBriefing is the briefing the route serves, before the route decides about
// AI generation: the briefing and its post-processing. With strict (the screen
// path) every failed read is an error.
func (h *Handler) readBriefing(ctx context.Context, db *storage.DB, schema, lang string, strict bool) (*health.BriefingResponse, error) {
	resp, err := readBriefingCapture(ctx, db, lang, strict)
	if err != nil {
		return nil, err
	}
	if resp != nil {
		// A strict failure is returned with the finished briefing, after every
		// step the route takes has run.
		return resp, h.finishBriefing(ctx, db, schema, resp, lang, strict, func() error { return h.applyInsightVerdict(ctx, db, schema, resp, lang, strict) })
	}
	return resp, nil
}

// kickBriefingAI starts the AI narrative when the briefing has none cached, so
// the next read of it finds the text. The route and the screen path share it.
func (h *Handler) kickBriefingAI(ctx context.Context, db *storage.DB, schema, lang string, resp *health.BriefingResponse) {
	if resp == nil || resp.AIInsight != "" {
		return
	}
	ensure := h.ensureBriefingAI
	if ensure == nil {
		ensure = func(db *storage.DB, cfg storage.AIConfig, lang string) bool {
			return db.EnsureTodayAIInsightAsync(cfg, lang)
		}
	}
	ensure(db, db.GetAIConfig(h.mgr.AIDefaultsFor(ctx, schema)), lang)
}

// ScreenBriefing is the briefing of /api/health-briefing for a screen: the same
// reads with the same effects as the route, including the AI regeneration kick
// of an empty AIInsight, and an error where the route would fall back.
func (h *Handler) ScreenBriefing(ctx context.Context, db *storage.DB, schema, lang string) (*health.BriefingResponse, error) {
	resp, err := h.readBriefing(ctx, db, schema, lang, true)
	h.kickBriefingAI(ctx, db, schema, lang, resp)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// todayInsightsError is a failed Today read with the status the route serves.
type todayInsightsError struct {
	Status int
	Msg    string
}

func (e *todayInsightsError) Error() string { return e.Msg }

// buildTodayInsights is the body of /api/today-insights, shared by the route and
// the screen path: a fallback revision queues its insight_day receipt in both,
// because the receipt is what starts generation. With strict a failed revision
// read is returned; the route logs it and answers from the fallback.
func (h *Handler) buildTodayInsights(ctx context.Context, db *storage.DB, schema, lang string, now time.Time, strict bool, capture *health.BriefingResponse, updating bool) (clientapi.TodayInsightsResponse, error) {
	if capture == nil {
		updating = db.LiveRefreshPending(time.Now(), true)
	}
	var snapshot *health.DailyInsightSnapshot
	var briefing *health.BriefingResponse
	var err error
	if capture == nil {
		snapshot, briefing, err = db.BuildTodayInsight(ctx, lang, now)
	} else {
		snapshot, briefing, err = db.BuildTodayInsightFromBriefing(ctx, lang, now, capture)
	}
	if snapshot == nil || briefing == nil {
		if err != nil {
			return clientapi.TodayInsightsResponse{}, &todayInsightsError{Status: http.StatusInternalServerError, Msg: err.Error()}
		}
		return clientapi.TodayInsightsResponse{}, &todayInsightsError{Status: http.StatusServiceUnavailable, Msg: "today insight snapshot unavailable"}
	}
	if snapshot.Date != db.TodayContext(ctx) {
		// The first upload of the day is being calculated: released clients wait a
		// whole minute after an error, so tell them to ask again soon.
		if !strict && storage.TodayInsightsB1PreviewEnabled(db) && (updating || db.LiveRefreshPending(time.Now(), false)) {
			if capture != nil {
				// Its own decision stays with its date; there is no view of today to apply.
				if err := h.finishBriefing(ctx, db, schema, capture, lang, strict, func() error { return nil }); err != nil {
					return clientapi.TodayInsightsResponse{}, err
				}
			}
			return firstUploadResponse(snapshot, capture, lang, db.LocalTimeContext(ctx, now)), nil
		}
		// Do not relabel yesterday's latest sample as Today. The client can
		// retain its last factual response and retry after ingestion catches up.
		return clientapi.TodayInsightsResponse{}, &todayInsightsError{Status: http.StatusServiceUnavailable, Msg: "today insight data unavailable"}
	}
	// fresh is true only on a confirmed exact publication; any lookup error
	// keeps the factual response and reports it as not fresh.
	fresh := false
	resp := clientapi.TodayInsightsResponse{DailyInsightSnapshot: snapshot}
	var strictErr error
	v, rev, viewErr := db.InsightDayView(ctx, briefing, lang, now, db.MorningClockAtContext(ctx, h.mgr.NotifyDefaultsFor(schema), now))
	if viewErr != nil {
		if strict {
			strictErr = fmt.Errorf("today insights: insight_day: %w", viewErr)
		}
		log.Printf("today insights: insight_day: %v", viewErr)
	}
	if v != nil && v.Verdict != nil {
		fresh = rev.Fresh()
		resp.Verdict, resp.Monitor, resp.Findings, resp.Lines, resp.Evening = v.Verdict, v.Monitor, v.Findings, v.Lines, v.Evening
		if slices.ContainsFunc(resp.Monitor, func(t health.InsightMonitorTile) bool { return t.Key == "spo2" }) {
			var wake *int
			if rev.Inputs != nil {
				wake = rev.Inputs.TypicalWakeMin
			}
			// Extra facts of one tile: without them the night value stands alone.
			if day, err := db.OxygenDay(ctx, snapshot.Date, wake); err != nil {
				log.Printf("today insights: oxygen day: %v", err)
			} else {
				insight.AddOxygenDay(resp.Monitor, day, snapshot.Date, lang)
			}
		}
	}
	// A failed shared read must still give the worker a chance to publish
	// this capture. Queue the idempotent receipt without reading a new bank.
	if (capture != nil && viewErr != nil && ctx.Err() == nil) || (rev != nil && rev.Source == insight.SourceFallback) {
		if err := db.EnsureInsightReceipt(ctx, briefing); err != nil {
			log.Printf("today insights: queue insight_day receipt: %v", err)
		}
	}
	resp.Generation = clientapi.TodayInsightsGeneration{
		State: storage.DailyInsightStateDisabled, NarrativeMode: storage.TodayInsightsB1NarrativeModeDisabled,
		FreshForSnapshot: fresh, Slots: disabledTodayInsightNarrativeSlots(fresh),
	}
	// Read only. Workers own scheduling, invalidation and provider calls.
	if fresh && resp.Verdict.State == "ready" && resp.Verdict.DayPart == snapshot.DayPart && storage.TodayInsightsB1PreviewEnabled(db) {
		cfg := db.GetAIConfig(h.mgr.AIDefaultsFor(ctx, schema))
		if storage.TodayAIInsightGenerationEnabled(db, cfg.ForInsight("default", lang)) {
			if entries, e := db.GetDailyInsightNarrativeSlots(snapshot.Date, lang); e == nil {
				if rendered, slots, e := resolveRoutedInsights(snapshot, lang, entries, func(in health.AIInsightInput) (health.AIInsightInput, string, bool) {
					r := cfg.ForInsight(in.Slot, lang)
					in = db.InsightMaterial(r, snapshot, in)
					return in, storage.AIInsightGenerationFingerprint(r, lang), r.InsightDecision(in, entries[in.Slot], time.Now()).Reason == "generate"
				}); e == nil {
					applyTodayAIInsights(&resp, rendered, slots)
					snapshot = rendered
				}
			}
		}
	}
	if resp.Verdict != nil && resp.Verdict.Conclusion != "" {
		applyConclusionGeneration(&resp)
		snapshot = resp.DailyInsightSnapshot
	}
	if capture != nil {
		err := h.finishBriefing(ctx, db, schema, capture, lang, strict, func() error { storage.ApplyInsightView(capture, v); return nil })
		h.kickBriefingAI(ctx, db, schema, lang, capture)
		if err != nil && strictErr == nil {
			strictErr = err
		}
		resp.Briefing = capture
		briefing = capture
	}
	if fresh {
		if capture == nil && snapshot.DayPart == "morning" && resp.Verdict.State == "ready" && resp.Verdict.Routine {
			briefing.SleepDurationComparison = db.GetSleepDurationComparison(ctx, snapshot.Date)
		}
		resp.DayStory = health.BuildDayStory(snapshot, briefing, resp.Verdict, lang, resp.Generation.NarrativeMode == storage.TodayInsightsB1NarrativeModePreview && resp.Generation.State == storage.DailyInsightStateReady)
	}
	if resp.Verdict != nil && resp.Verdict.Conclusion != "" {
		if capture != nil {
			labelConclusionWording(&resp)
		}
		if resp.NormChange, err = db.NormChange(ctx, snapshot.Date, lang, resp.Verdict.Conclusion); err != nil {
			log.Printf("today insights: norm change: %v", err)
		}
	}
	// A valid AI phrasing of this exact revision (flag off by default). No
	// text, for any reason, leaves ai_insight out and the state disabled.
	if resp.Generation.NarrativeMode == storage.TodayInsightsB1NarrativeModeDisabled && (resp.Verdict == nil || resp.Verdict.Conclusion == "") {
		if phrased := db.ReadInsightPhrasing(ctx, v, rev, lang); phrased != nil && resp.DailyInsightSnapshot != nil {
			resp.DailyInsightSnapshot.AIInsight = storage.PhrasingAIInsight(phrased.Output, snapshot.Date, phrased.At)
			resp.Generation.State = storage.DailyInsightStateReady
		}
	}
	if strictErr != nil {
		// Every step of the route has run; the screen gets the error.
		return clientapi.TodayInsightsResponse{}, strictErr
	}
	if storage.TodayInsightsB1PreviewEnabled(db) && (updating || db.LiveRefreshPending(time.Now(), fresh)) {
		markTodayUpdating(&resp.Generation)
	}
	return resp, nil
}

// firstUploadRetrySeconds lets the three fast checks of released clients cover
// the first pass of the day, which is longer than an ordinary one.
const firstUploadRetrySeconds = 20

// firstUploadResponse answers while today has no calculated day yet: the latest
// day under its own date and a status instead of its conclusion. Yesterday's
// advice, findings and domain texts never speak for today.
func firstUploadResponse(latest *health.DailyInsightSnapshot, capture *health.BriefingResponse, lang string, localNow time.Time) clientapi.TodayInsightsResponse {
	verdict := insight.Updating(lang, localNow)
	snapshot := &health.DailyInsightSnapshot{
		Date: latest.Date, DecisionID: latest.DecisionID, Version: latest.Version, UpdatedAt: latest.UpdatedAt,
		Primary: health.DailyInsight{State: "updating", AnswerKind: health.DailyInsightAnswerDataGuidance,
			Title: verdict.Title, Observation: verdict.Reason, EvidenceIDs: []string{}, Fallback: true},
		Domains: []health.DailyInsightDomain{}, Evidence: []health.DailyInsightEvidence{}, Changes: []health.DailyInsightChange{},
	}
	if capture != nil {
		b := *capture
		b.DailyDecision, b.TodayGuidance, b.ReadinessTip, b.Verdict, b.AIInsight = nil, nil, "", nil, ""
		capture = &b
	}
	resp := clientapi.TodayInsightsResponse{Briefing: capture, DailyInsightSnapshot: snapshot, Verdict: verdict,
		Generation: clientapi.TodayInsightsGeneration{Slots: disabledTodayInsightNarrativeSlots(false)}}
	markTodayUpdating(&resp.Generation)
	resp.Generation.RetryAfterSeconds = firstUploadRetrySeconds
	return resp
}

// todayUpdatingRetrySeconds spaces the three fast checks released clients make
// while Today is generating: together they outlast an ordinary pass.
const todayUpdatingRetrySeconds = 15

// markTodayUpdating tells clients that a just accepted upload is still being
// calculated. The facts of the response stay as they are.
func markTodayUpdating(g *clientapi.TodayInsightsGeneration) {
	g.State = storage.DailyInsightStateGenerating
	g.NarrativeMode = storage.TodayInsightsB1NarrativeModePreview
	g.RetryAfterSeconds = todayUpdatingRetrySeconds
}

// ScreenTodayInsights is the /api/today-insights response for a screen, with
// the route's effects. A failure is a *todayInsightsError carrying the status the
// route would answer, or a plain error for a failed revision read.
func (h *Handler) ScreenTodayInsights(ctx context.Context, db *storage.DB, schema, lang string, now time.Time) (clientapi.TodayInsightsResponse, error) {
	return h.buildTodayInsights(ctx, db, schema, lang, now, true, nil, false)
}

// readinessSummaryError marks a failure of the change summary, which the route
// answers as a plain 500 (a deadline there is not "history busy").
type readinessSummaryError struct{ error }

func (e *readinessSummaryError) Unwrap() error { return e.error }

// readReadinessResponse is the body of /api/readiness-history: the scored
// points, their provenance and the change over the window. The route and the
// screen path share it, background save included.
func readReadinessResponse(ctx context.Context, db *storage.DB, days int) (clientapi.ReadinessHistoryResponse, error) {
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

// ScreenReadinessResponse is the /api/readiness-history response (points,
// provenance and ReadinessChange) for the last days days, with the route's
// effects.
func ScreenReadinessResponse(ctx context.Context, db *storage.DB, days int) (clientapi.ReadinessHistoryResponse, error) {
	return readReadinessResponse(ctx, db, days)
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
	return readMetricQuantities(ctx, db, metric, from, to, "day", resolved, false)
}
