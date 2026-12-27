package storage

import (
	"context"
	"testing"
)

func TestVerifyHistoricalDailyInsightReadAccess(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()

	if err := db.VerifyHistoricalDailyInsightReadAccess(context.Background()); err != nil {
		t.Fatalf("historical insight read access: %v", err)
	}
}

func TestDailyScoreWindowPrependsFreshSelectedDateBeforeCacheCatchesUp(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	recordID := insertTestRawRecord(t, db, "fresh-selected-date")
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, hrv_avg) VALUES ('2026-09-01', 50)`); err != nil {
		t.Fatalf("seed older daily score: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality)
		VALUES ($1, 'heart_rate_variability', 'ms', '2026-09-02 08:00:00 +0000', 80, 'Apple Watch', 'ok')`, recordID); err != nil {
		t.Fatalf("seed fresh metric: %v", err)
	}
	got := db.rawMetricsFromDailyScoresAt("2026-09-02", true)
	if got == nil || len(got.Daily) < 2 || got.Daily[0].Date != "2026-09-02" ||
		got.Daily[0].HRV == nil || *got.Daily[0].HRV != 80 ||
		len(got.HRVWithDates) == 0 || got.HRVWithDates[0].Date != "2026-09-02" {
		t.Fatalf("fresh selected date missing from cache-backed window: %#v", got)
	}
}

// Historical candidates are a point-in-time corpus. A later sync must never
// change a candidate's metric window just because metric_points retains both
// days. This covers the cache supplement (night sleep/nap), raw fallback, and
// wrist-temperature fallback used by BuildHistoricalDailyInsightSnapshot.
func TestHistoricalDailyInsightMetricWindowsExcludeFutureDates(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()

	ctx := context.Background()
	recordID := insertTestRawRecord(t, db, "historical-insight-bounds")
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality) VALUES
			($1, 'night_sleep_total', 'hr', '2026-09-01 08:00:00 +0000', 7, 'Apple Watch', 'ok'),
			($1, 'night_sleep_total', 'hr', '2026-09-02 08:00:00 +0000', 99, 'Apple Watch', 'ok'),
			($1, 'nap_total', 'hr', '2026-09-01 14:00:00 +0000', 1, 'Apple Watch', 'ok'),
			($1, 'nap_total', 'hr', '2026-09-02 14:00:00 +0000', 99, 'Apple Watch', 'ok'),
			($1, 'heart_rate_variability', 'ms', '2026-09-01 08:00:00 +0000', 50, 'Apple Watch', 'ok'),
			($1, 'heart_rate_variability', 'ms', '2026-09-02 08:00:00 +0000', 999, 'Apple Watch', 'ok'),
			($1, 'wrist_temperature', 'C', '2026-09-01 08:00:00 +0000', 0.5, 'Apple Watch', 'ok'),
			($1, 'wrist_temperature', 'C', '2026-09-02 08:00:00 +0000', 99, 'Apple Watch', 'ok')`, recordID); err != nil {
		t.Fatalf("seed metric points: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO daily_scores (date, hrv_avg, sleep_total)
		VALUES ('2026-09-01', 50, 7)`); err != nil {
		t.Fatalf("seed daily score: %v", err)
	}

	cached := db.rawMetricsFromDailyScoresAt("2026-09-01", false)
	if cached == nil || len(cached.NightSleep) != 1 || cached.NightSleep[0] != 7 || len(cached.Nap) != 1 || cached.Nap[0] != 1 {
		t.Fatalf("cache-backed historical raw metrics included future sleep data: %#v", cached)
	}
	if got, err := db.nightTemperatures(ctx, "2026-08-02", "2026-09-01"); err != nil || len(got) != 1 || got["2026-09-01"] != 0.5 {
		t.Fatalf("historical wrist temperature = %#v, %v, want only 2026-09-01 value", got, err)
	}

	raw := db.rawMetricsFromPoints("2026-09-01")
	if raw == nil || len(raw.HRV) != 1 || raw.HRV[0] != 50 {
		t.Fatalf("raw historical HRV = %#v, want only 2026-09-01 value", raw)
	}
	for _, day := range raw.Daily {
		if day.Date > "2026-09-01" {
			t.Fatalf("raw historical window leaked future day %q", day.Date)
		}
	}
}

func TestHistoricalDailyInsightSnapshotKeepsOtherCandidatesWhenB0TablesAreAbsent(t *testing.T) {
	defer withLegacyReadinessInputs()()
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	recordID := insertTestRawRecord(t, db, "historical-insight-without-b0")
	// The recovery claim requires a final same-day reading and a non-routine band.
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality)
		SELECT $1::bigint, 'heart_rate_variability', 'ms', '2026-09-01 ' || hour || ':00:00 +0000', 90, 'Apple Watch', 'ok'
		FROM unnest(ARRAY['05','06','07','08']) AS hour
		UNION ALL VALUES
			($1::bigint, 'resting_heart_rate', 'count/min', '2026-09-01 08:00:00 +0000', 55, 'Apple Watch', 'ok'),
			($1::bigint, 'sleep_total', 'hr', '2026-09-01 08:00:00 +0000', 8, 'Apple Watch', 'ok')`, recordID); err != nil {
		t.Fatalf("seed historical metrics: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO daily_scores (date, hrv_avg, rhr_avg, sleep_total)
		SELECT (DATE '2026-09-01' - n)::text, 40 + n % 4, 65 + n % 3, 7 + 0.1 * (n % 2)
		FROM generate_series(1, 28) n
		UNION ALL VALUES ('2026-09-01', 90, 55, 8)`); err != nil {
		t.Fatalf("seed historical scores: %v", err)
	}
	recoveryClaim := func() string {
		t.Helper()
		snapshot, err := db.BuildHistoricalDailyInsightSnapshot(ctx, "2026-09-01", "en")
		if err != nil || snapshot == nil || snapshot.Date != "2026-09-01" {
			t.Fatalf("historical snapshot = %#v, err = %v", snapshot, err)
		}
		for _, domain := range snapshot.Domains {
			if domain.Key == "recovery" {
				return domain.Insight.ClaimID
			}
		}
		t.Fatal("snapshot lacks recovery domain")
		return ""
	}
	before := recoveryClaim()
	if before != "recovery_readiness_context" {
		t.Fatalf("fixture recovery claim = %q, want recovery_readiness_context", before)
	}
	if _, err := db.pool.Exec(ctx, `DROP VIEW sleep_duration_reference_v1; DROP TABLE completed_night_sleep`); err != nil {
		t.Fatalf("drop absent B0 table: %v", err)
	}
	// The shared full DB is reused by later tests that read the night series: restore what this test dropped.
	defer func() {
		if err := db.EnsureCompletedNightSleepTableContext(ctx); err != nil {
			t.Fatalf("restore completed_night_sleep: %v", err)
		}
		if err := db.ensureSleepDurationReference(ctx); err != nil {
			t.Fatalf("restore sleep_duration_reference_v1: %v", err)
		}
	}()

	if after := recoveryClaim(); after != before {
		t.Fatalf("recovery claim after dropping B0 = %q, want %q", after, before)
	}
}

func TestHistoricalDailyInsightSnapshotRetainsSameDayHRVSampleConfidence(t *testing.T) {
	defer withLegacyReadinessInputs()()
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	recordID := insertTestRawRecord(t, db, "historical-readiness-samples")
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality) VALUES
			($1, 'heart_rate_variability', 'ms', '2026-09-01 06:00:00 +0000', 50, 'Apple Watch', 'ok'),
			($1, 'heart_rate_variability', 'ms', '2026-09-01 07:00:00 +0000', 52, 'Apple Watch', 'ok'),
			($1, 'heart_rate_variability', 'ms', '2026-09-01 08:00:00 +0000', 54, 'Apple Watch', 'ok'),
			($1, 'heart_rate_variability', 'ms', '2026-09-01 09:00:00 +0000', 56, 'Apple Watch', 'ok'),
			($1, 'resting_heart_rate', 'count/min', '2026-09-01 08:00:00 +0000', 58, 'Apple Watch', 'ok'),
			($1, 'sleep_total', 'hr', '2026-09-01 08:00:00 +0000', 7, 'Apple Watch', 'ok')`, recordID); err != nil {
		t.Fatalf("seed historical metrics: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO daily_scores (date, hrv_avg, rhr_avg, sleep_total)
		VALUES ('2026-09-01', 53, 58, 7)`); err != nil {
		t.Fatalf("seed historical score: %v", err)
	}
	// Readiness needs at least two components, each against a baseline of earlier days.
	if _, err := db.pool.Exec(ctx, `
		INSERT INTO daily_scores (date, hrv_avg, rhr_avg, sleep_total)
		SELECT ('2026-09-01'::date - g)::text, 50 + (g % 3), 58 + (g % 2), 7 + (g % 3) * 0.25 FROM generate_series(1,30) g`); err != nil {
		t.Fatalf("seed historical baseline: %v", err)
	}

	snapshot, err := db.BuildHistoricalDailyInsightSnapshot(ctx, "2026-09-01", "en")
	if err != nil {
		t.Fatalf("build historical snapshot: %v", err)
	}
	for _, domain := range snapshot.Domains {
		if domain.Key == "recovery" {
			if domain.DataState != "fresh" {
				t.Fatalf("recovery state = %q, want fresh from four same-day HRV samples", domain.DataState)
			}
			return
		}
	}
	t.Fatal("historical snapshot lacks recovery domain")
}
