package main

import (
	"context"
	"log"
	"time"

	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

// Independent recovery keeps optional provider work away from report timing.
func runAIInsightLifecycle(ctx context.Context, db *storage.DB, mgr *tenants.Manager, schema string, defaults storage.NotifyConfig) {
	tick := func(trigger string) {
		cfg := db.GetAIConfig(mgr.AIDefaultsFor(ctx, schema))
		lang := db.GetNotifyConfig(defaults).Lang
		if lang != "ru" && lang != "sr" {
			lang = "en"
		}
		bounded, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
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
