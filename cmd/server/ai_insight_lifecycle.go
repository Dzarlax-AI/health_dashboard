package main

import (
	"context"
	"health-receiver/internal/mcpserver"
	"log"
	"os"
	"time"

	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

// Independent recovery keeps optional provider work away from report timing.
func runAIInsightLifecycle(ctx context.Context, db *storage.DB, mgr *tenants.Manager, schema string, defaults storage.NotifyConfig) {
	if os.Getenv("HEALTH_INSIGHT_MCP_PATTERNS") != "0" {
		stop := db.StartPatterns(ctx, mcpserver.PatternSearch(db, schema))
		defer stop()
	}
	workouts := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-workouts:
				cfg := db.GetAIConfig(mgr.AIDefaultsFor(ctx, schema))
				lang := db.GetNotifyConfig(defaults).Lang
				if lang != "ru" && lang != "sr" {
					lang = "en"
				}
				for _, locale := range db.WorkoutAnalysisLocales(lang, time.Now()) {
					if ctx.Err() != nil {
						return
					}
					bounded, cancel := context.WithTimeout(ctx, 90*time.Second)
					err := db.RefreshWorkoutAnalysis(bounded, cfg, locale)
					cancel()
					if err != nil && ctx.Err() == nil {
						log.Print("AI workout analysis deferred")
					}
				}
			}
		}
	}()
	tick := func(trigger string) {
		select {
		case workouts <- struct{}{}:
		default:
		}
		cfg := db.GetAIConfig(mgr.AIDefaultsFor(ctx, schema))
		lang := db.GetNotifyConfig(defaults).Lang
		if lang != "ru" && lang != "sr" {
			lang = "en"
		}
		bounded, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := db.AdvanceDayConclusion(bounded, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("day conclusion: advance: %v", err)
		}
		if err := db.RefreshCurrentAIInsights(bounded, cfg, lang, trigger); err != nil && ctx.Err() == nil {
			log.Printf("AI insight lifecycle: refresh: %v", err)
		}
		// Insights v2 phrasing: off unless HEALTH_INSIGHT_PHRASING_ENABLED=1;
		// at most one provider attempt per profile, language and day.
		if trigger == "lifecycle" && storage.InsightPhrasingEnabled() {
			now := time.Now()
			if err := db.RefreshInsightPhrasing(bounded, cfg, lang, now, db.MorningClockAt(defaults, now), defaults); err != nil && ctx.Err() == nil {
				log.Printf("AI insight lifecycle: phrasing: %v", err)
			}
		}
	}
	// Do not let a workout review delay the per-tenant Today loop.
	// A single buffered wake coalesces simultaneous uploads.
	tick("lifecycle")
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-db.InsightUpdates():
			tick("event")
		case <-ticker.C:
			tick("lifecycle")
		}
	}
}
