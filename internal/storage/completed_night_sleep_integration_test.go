package storage

import (
	"context"
	"testing"
	"time"

	"health-receiver/internal/health"
)

// This is deliberately DB-backed: the safety boundary is the exact join
// between an adapter commitment and its raw night_sleep_total point, not the
// pure B0 calculation alone.
func TestCompletedNightSleepRequiresCommittedRawPoint(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatalf("load test timezone: %v", err)
	}
	if err := db.SaveSettings(map[string]string{"timezone": "Europe/Belgrade"}); err != nil {
		t.Fatalf("set tenant timezone: %v", err)
	}
	wakeDate := "2026-09-10"
	metricDate := "2026-09-10 00:00:00 +0200"
	source := "Apple Watch"
	recordID := insertTestRawRecord(t, db, "completed-night-sleep")
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO metric_points (health_record_id,metric_name,units,date,qty,source,quality)
		VALUES ($1,'night_sleep_total','hr',$2,7.25,$3,'ok')`, recordID, metricDate, source); err != nil {
		t.Fatalf("seed night_sleep_total: %v", err)
	}
	start := time.Date(2026, 9, 9, 12, 0, 0, 0, loc)
	end := start.Add(24 * time.Hour)
	if err := db.SaveNightSleepCoverageCommitment(ctx, NightSleepCoverageCommitment{
		WakeDate: wakeDate, MetricDate: metricDate, Source: source, SourceEpoch: "health-sync-ios-v1",
		CaptureCompleteness: health.NightCaptureComplete, CoverageGeneration: "scan-1",
		CoveredIntervalStart: start, CoveredIntervalEnd: end, ObservedAt: end,
		InputHash: "coverage-input-1",
	}); err != nil {
		t.Fatalf("save coverage commitment: %v", err)
	}

	morning := time.Date(2026, 9, 10, 10, 0, 0, 0, loc)
	if err := db.ReconcileCompletedNightSleep(ctx, wakeDate, morning); err != nil {
		t.Fatalf("reconcile morning: %v", err)
	}
	nights, err := storedNights(t, db, wakeDate, wakeDate)
	if err != nil || len(nights) != 1 {
		t.Fatalf("read canonical night: nights=%#v err=%v", nights, err)
	}
	// A complete record is final at once: nothing waits for the evening.
	if got := nights[0]; got.DurationHours != 7.25 || got.FinalizationState != health.NightFinalFinal || got.ClaimEligibility != health.NightClaimEligible || got.FinalizedAt == nil {
		t.Fatalf("morning canonical night = %#v", got)
	}
}

func TestNightCoverageIdenticalReplayPreservesOriginalObservation(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)
	c := NightSleepCoverageCommitment{WakeDate: "2026-09-10", MetricDate: "2026-09-10 00:00:00 +0000", Source: "Apple Watch", SourceEpoch: "ios", CaptureCompleteness: health.NightCapturePartial, CoverageGeneration: "same-generation", CoveredIntervalStart: start, CoveredIntervalEnd: start.Add(24 * time.Hour), ObservedAt: start.Add(time.Hour), InputHash: "same-input"}
	if err := db.SaveNightSleepCoverageCommitment(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.ObservedAt = c.ObservedAt.Add(time.Hour)
	if err := db.SaveNightSleepCoverageCommitment(ctx, c); err != nil {
		t.Fatal(err)
	}
	var got time.Time
	if err := db.pool.QueryRow(ctx, `SELECT observed_at FROM night_sleep_coverage_commitments WHERE wake_date=$1 AND source=$2`, c.WakeDate, c.Source).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !got.Equal(start.Add(time.Hour)) {
		t.Fatalf("identical replay changed observation: %s", got)
	}
	// Receipt time and opaque generation do not order different inputs: a
	// delayed replay and a legitimate correction remain indistinguishable.
}

// storedNights reads completed_night_sleep itself: the writer's own rows.
func storedNights(t *testing.T, db *DB, from, to string) (nights []health.CompletedNightSleep, err error) {
	t.Helper()
	rows, err := db.pool.Query(t.Context(), `SELECT wake_date,duration_hours,source,capture_completeness,duration_assessment,finalization_state,claim_eligibility,finalized_at
		FROM completed_night_sleep WHERE wake_date BETWEEN $1 AND $2 ORDER BY wake_date`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n health.CompletedNightSleep
		if err := rows.Scan(&n.WakeDate, &n.DurationHours, &n.Source, &n.CaptureCompleteness, &n.DurationAssessment, &n.FinalizationState, &n.ClaimEligibility, &n.FinalizedAt); err != nil {
			return nil, err
		}
		nights = append(nights, n)
	}
	return nights, rows.Err()
}
