package storage

import (
	"context"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func epochAndValidPoints() []MetricPoint {
	return []MetricPoint{
		{MetricName: "active_energy", Units: "kcal", Date: "1970-01-01 00:00:00 +0000", Qty: 5, Source: "Watch"},
		{MetricName: "active_energy", Units: "kcal", Date: "2026-06-10 08:00:00 +0000", Qty: 7, Source: "Watch"},
	}
}

func assertOnlyValidPointStored(t *testing.T, db *DB, writer string) {
	t.Helper()
	var total, epoch int
	if err := db.pool.QueryRow(context.Background(), `SELECT COUNT(*), COUNT(*) FILTER (WHERE date < '2000') FROM metric_points WHERE metric_name LIKE '%active_energy'`).Scan(&total, &epoch); err != nil {
		t.Fatalf("%s: %v", writer, err)
	}
	if total != 1 || epoch != 0 {
		t.Fatalf("%s: stored total=%d epoch=%d, want only the valid point", writer, total, epoch)
	}
}

func TestPointWritersSkipDatesBeforeCutoff(t *testing.T) {
	t.Run("InsertPoints", func(t *testing.T) {
		db, cleanup := testDB(t)
		defer cleanup()
		id, err := db.InsertRaw(Record{ContentType: "application/json", Payload: "{}"})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.InsertPoints(id, epochAndValidPoints()); err != nil {
			t.Fatal(err)
		}
		assertOnlyValidPointStored(t, db, "InsertPoints")
	})
	t.Run("InsertAcceptedPointsWithDates", func(t *testing.T) {
		db, cleanup := testDB(t)
		defer cleanup()
		id, err := db.InsertRaw(Record{ContentType: "application/json", Payload: "{}"})
		if err != nil {
			t.Fatal(err)
		}
		written, dates, err := db.InsertAcceptedPointsWithDates(id, epochAndValidPoints(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(written) != 1 || len(dates) != 1 || dates[0] != "2026-06-10" {
			t.Fatalf("written=%v dates=%v", written, dates)
		}
		assertOnlyValidPointStored(t, db, "InsertAcceptedPointsWithDates")
	})
	t.Run("BulkInsertPoints", func(t *testing.T) {
		db, cleanup := testDB(t)
		defer cleanup()
		inserted, err := db.BulkInsertPoints("epoch guard", epochAndValidPoints())
		if err != nil {
			t.Fatal(err)
		}
		if inserted != 1 {
			t.Fatalf("inserted=%d, want 1", inserted)
		}
		assertOnlyValidPointStored(t, db, "BulkInsertPoints")
	})
	t.Run("ImportSession", func(t *testing.T) {
		db, cleanup := testDB(t)
		defer cleanup()
		session := beginTestXMLImport(t, db, "epoch-guard-writers")
		if err := session.AddPoints(epochAndValidPoints()); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Commit(); err != nil {
			t.Fatal(err)
		}
		assertOnlyValidPointStored(t, db, "ImportSession")
	})
}

func TestSleepWritersSkipDatesBeforeCutoff(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	loc := db.reportTZLocation()
	count := func(query string) int {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(ctx, query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Period coverage and its episodes.
	period := func(wake string) (SleepPeriodCoverageCommitment, []CompletedSleepEpisodeCommitment) {
		day, err := time.ParseInLocation("2006-01-02", wake, loc)
		if err != nil {
			t.Fatal(err)
		}
		end := time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, loc)
		start := end.AddDate(0, 0, -1)
		observed := time.Now().UTC()
		coverage := SleepPeriodCoverageCommitment{
			WakeDate: wake, SourceEpoch: "e1", CaptureCompleteness: health.SleepBalanceCoverageComplete,
			CoverageGeneration: "g1", CoveredIntervalStart: start, CoveredIntervalEnd: end, ObservedAt: observed, InputHash: "h-" + wake,
		}
		episode := CompletedSleepEpisodeCommitment{
			EpisodeID: "ep-" + wake, WakeDate: wake, Start: end.Add(-10 * time.Hour), End: end.Add(-4 * time.Hour), Source: "Watch",
			SourceEpoch: "e1", InputHash: "eh-" + wake, CoverageGeneration: "g1", CaptureState: health.SleepBalanceCoverageComplete,
			DurationAssessment: health.NightDurationPlausible, ObservedAt: observed,
		}
		return coverage, []CompletedSleepEpisodeCommitment{episode}
	}
	recordID, err := db.InsertRaw(Record{ContentType: "application/json", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	for _, wake := range []string{"1970-01-01", "2026-06-10"} {
		coverage, episodes := period(wake)
		if _, err := db.ApplyIngestSleepPeriodSnapshot(ctx, recordID, coverage, episodes); err != nil {
			t.Fatalf("period %s: %v", wake, err)
		}
	}
	if got := count(`SELECT COUNT(*) FROM sleep_period_coverage WHERE wake_date < '2000'`) + count(`SELECT COUNT(*) FROM completed_sleep_episode WHERE wake_date < '2000'`); got != 0 {
		t.Fatalf("epoch period/episode rows stored: %d", got)
	}
	if count(`SELECT COUNT(*) FROM sleep_period_coverage WHERE wake_date = '2026-06-10'`) != 1 ||
		count(`SELECT COUNT(*) FROM completed_sleep_episode WHERE wake_date = '2026-06-10'`) != 1 {
		t.Fatal("valid period or episode not stored")
	}

	// Night coverage commitments.
	observed := time.Now().UTC()
	for _, wake := range []string{"1970-01-01", "2026-06-10"} {
		commitment := NightSleepCoverageCommitment{
			WakeDate: wake, MetricDate: wake + " 06:00:00 +0000", Source: "Watch", SourceEpoch: "e1",
			CaptureCompleteness: health.NightCaptureComplete, CoverageGeneration: "g1",
			CoveredIntervalStart: observed.Add(-12 * time.Hour), CoveredIntervalEnd: observed, ObservedAt: observed, InputHash: "n-" + wake,
		}
		if err := saveNightSleepCoverage(ctx, db.pool, commitment); err != nil {
			t.Fatalf("night coverage %s: %v", wake, err)
		}
	}
	if count(`SELECT COUNT(*) FROM night_sleep_coverage_commitments WHERE wake_date < '2000'`) != 0 ||
		count(`SELECT COUNT(*) FROM night_sleep_coverage_commitments WHERE wake_date = '2026-06-10'`) != 1 {
		t.Fatal("night coverage guard failed")
	}

	// Completed nights.
	for _, wake := range []string{"1970-01-01", "2026-06-10"} {
		night := health.CompletedNightSleep{
			WakeDate: wake, DurationHours: 7, Source: "Watch", SourceEpoch: "e1", InputHash: "c-" + wake,
			CaptureCompleteness: health.NightCaptureComplete, DurationAssessment: health.NightDurationPlausible,
			FinalizationState: "provisional", ClaimEligibility: "eligible", ObservedAt: observed,
			AlgorithmVersion: "v1", CoverageGeneration: "g1",
		}
		if err := db.SaveCompletedNightSleep(ctx, night, map[string]string{}); err != nil {
			t.Fatalf("completed night %s: %v", wake, err)
		}
	}
	if count(`SELECT COUNT(*) FROM completed_night_sleep WHERE wake_date < '2000'`) != 0 ||
		count(`SELECT COUNT(*) FROM completed_night_sleep WHERE wake_date = '2026-06-10'`) != 1 {
		t.Fatal("completed night guard failed")
	}
}
