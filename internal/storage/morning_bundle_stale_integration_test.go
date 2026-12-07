package storage

import (
	"context"
	"testing"
	"time"

	"health-receiver/internal/ai"
	"health-receiver/internal/health"
)

// A populated bundle written for a partial night must be re-verified when the
// night completes, even though the decision ID is unchanged.
func TestTodayAIBundleStaleWhenNightCompletes(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	today := time.Now().UTC().Format("2006-01-02")
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,sample_count,min_val,max_val) VALUES('step_count',$1,'synthetic',10,1,10,10)`, today+" 08"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores(date,sleep_total,hrv_avg,steps) VALUES($1,5.6,55,10)`, today); err != nil {
		t.Fatal(err)
	}
	night := health.CompletedNightSleep{WakeDate: today, DurationHours: 5.6, Source: "synthetic", SourceEpoch: "epoch", InputHash: "partial-night", AlgorithmVersion: "v1", CaptureCompleteness: health.NightCapturePartial, DurationAssessment: health.NightDurationPlausible, FinalizationState: health.NightFinalProvisional, ClaimEligibility: health.NightClaimIneligible, ObservedAt: time.Now().UTC()}
	if err := db.SaveCompletedNightSleep(ctx, night, nil); err != nil {
		t.Fatal(err)
	}
	cfg := AIConfig{Provider: "openai", Providers: map[string]AIProviderSettings{"openai": {APIKey: "synthetic-test-key"}}}
	_, _, fingerprint, err := morningGenerationConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	briefing, err := db.GetHealthBriefing("en")
	if err != nil {
		t.Fatal(err)
	}
	if db.TodayAIBundleStale(ctx, cfg, "en", briefing) {
		t.Fatal("empty cache is not stale: the empty-bundle path handles it")
	}
	evidence, err := db.morningInsightEvidence(ctx, briefing, db.GetRawMetrics(), today, "en")
	if err != nil {
		t.Fatal(err)
	}
	blocks := map[string]string{}
	for _, key := range ai.GeneratedBlockOrder {
		blocks[key] = "synthetic " + key
	}
	if err := db.SaveAIBundle(today, "en", blocks, morningBundleHash(evidence, briefing, fingerprint)); err != nil {
		t.Fatal(err)
	}
	if db.TodayAIBundleStale(ctx, cfg, "en", briefing) {
		t.Fatal("matching bundle must not be stale")
	}
	night.CaptureCompleteness, night.InputHash = health.NightCaptureComplete, "complete-night"
	if err := db.SaveCompletedNightSleep(ctx, night, nil); err != nil {
		t.Fatal(err)
	}
	if !db.TodayAIBundleStale(ctx, cfg, "en", briefing) {
		t.Fatal("completing the night must mark the populated bundle stale")
	}
}
