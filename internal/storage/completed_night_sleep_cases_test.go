package storage

import (
	"context"
	"testing"
	"time"

	"health-receiver/internal/health"
)

// Cases of the former Go CanonicalizeCompletedNight unit tests, now exercised
// through the storage path that runs the completed_night_sleep_v1 macro.

func TestCompletedNightSleepRejectsCompleteCommitmentWithoutCoverage(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 10, 8, 0, 0, 0, time.UTC)
	err := db.SaveNightSleepCoverageCommitment(context.Background(), NightSleepCoverageCommitment{
		WakeDate: "2026-09-10", MetricDate: "2026-09-10 00:00:00 +0000", Source: "Watch", SourceEpoch: "initial",
		CaptureCompleteness: health.NightCaptureComplete, CoverageGeneration: "sync-1", ObservedAt: now, InputHash: "hash",
	})
	if err == nil {
		t.Fatal("complete record without coverage commitment was accepted")
	}
}

func TestCompletedNightSleepKeepsOutlierSeparateFromCapture(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	const wakeDate = "2026-09-10"
	const metricDate = "2026-09-10 00:00:00 +0000"
	recordID := insertTestRawRecord(t, db, "completed-night-outlier")
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO metric_points (health_record_id,metric_name,units,date,qty,source,quality)
		VALUES ($1,'night_sleep_total','hr',$2,2.5,'Watch','ok')`, recordID, metricDate); err != nil {
		t.Fatal(err)
	}
	end := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	if err := db.SaveNightSleepCoverageCommitment(ctx, NightSleepCoverageCommitment{
		WakeDate: wakeDate, MetricDate: metricDate, Source: "Watch", SourceEpoch: "initial",
		CaptureCompleteness: health.NightCaptureComplete, CoverageGeneration: "sync-1",
		CoveredIntervalStart: end.Add(-24 * time.Hour), CoveredIntervalEnd: end, ObservedAt: end, InputHash: "hash",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.ReconcileCompletedNightSleep(ctx, wakeDate, time.Date(2026, 9, 10, 19, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	nights, err := db.ListCompletedNightSleep(ctx, wakeDate, wakeDate)
	if err != nil || len(nights) != 1 {
		t.Fatalf("nights=%#v err=%v", nights, err)
	}
	got := nights[0]
	if got.CaptureCompleteness != health.NightCaptureComplete || got.DurationAssessment != health.NightDurationOutlier ||
		got.FinalizationState != health.NightFinalFinal || got.ClaimEligibility != health.NightClaimIneligible {
		t.Fatalf("canonical night = %#v", got)
	}
}
