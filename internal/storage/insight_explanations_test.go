package storage

import (
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func TestInsightExplanationSameNight(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	const day = "2026-12-15"
	if err := db.EnsureCompletedNightSleepTableContext(ctx); err != nil {
		t.Fatal(err)
	}
	_, err := db.pool.Exec(ctx, `insert into completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version)
 values('2026-12-15',6,'ring','e1','current','complete','plausible','final','eligible',now(),'v1')`)
	if err != nil {
		t.Fatal(err)
	}
	score, continuity, structure := 84, 98, 100
	b := &health.BriefingResponse{Date: day, SleepQuality: &health.SleepQualityBreakdown{ScorePct: &score, DurationPct: 86, ContinuityPct: &continuity, StructurePct: &structure, Confidence: "final"}}
	deep, rem, core := 72, 90, 198
	hours := 6.0
	night := health.MorningReportSleep{Date: day, ReportDate: day, Capture: "complete", Assessment: "plausible", Finalization: "final", Hours: &hours, InputHash: "current", Episode: &health.MorningSleepEpisode{AsleepMinutes: 360, DeepMinutes: &deep, REMMinutes: &rem, CoreMinutes: &core}}
	build := func() string {
		s := &health.DailyInsightSnapshot{Date: day}
		db.addInsightExplanations(ctx, s, b, night, time.UTC)
		var result string
		for _, f := range s.ExplanationFacts {
			result += f.ID + " " + f.Statement
		}
		return result
	}
	if got := build(); !strings.Contains(got, "sleep_score_factors") || !strings.Contains(got, "deep 72 min (20.0%)") || strings.Contains(got, "personal medians") {
		t.Fatal(got)
	}
	night.InputHash = "changed"
	if strings.Contains(build(), "sleep_phase_reference") {
		t.Fatal("stale reference")
	}
	night.Capture = "partial"
	if got := build(); got != "" {
		t.Fatal(got)
	}
}
