package storage

import (
	"context"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func TestBuildIllnessEvidenceInput_NightPulseIsTheOnlyRHREstimator(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	start, err := time.Parse(isoDate, "2026-01-01")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 36; i++ {
		d := start.AddDate(0, 0, i).Format(isoDate)
		rhr := 60.0 + float64((i%5)-2)
		load := 0.2
		steps := 4000.0
		calories := 2100.0
		if d >= "2026-02-02" && d <= "2026-02-05" {
			load = 3.0
		}
		if d == "2026-02-05" {
			rhr = 70.0
		}
		_, err := db.pool.Exec(ctx, `
			INSERT INTO daily_scores (date, rhr_avg, steps, calories, sustained_hr_load)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (date) DO UPDATE SET
				rhr_avg = excluded.rhr_avg,
				steps = excluded.steps,
				calories = excluded.calories,
				sustained_hr_load = excluded.sustained_hr_load
		`, d, rhr, steps, calories, load)
		if err != nil {
			t.Fatalf("seed daily score %s: %v", d, err)
		}
	}

	seedAwakeHRForLoad(t, db, daysRange("2026-01-05", 28), daysRange("2026-02-02", 4), 69, 8)

	// Without a night the daily Apple resting pulse (70 against 60) is not a fallback.
	in, err := db.BuildIllnessEvidenceInput("2026-02-05", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.RHR == nil || in.RHR.Status != "missing" || in.RHR.Value != 0 || in.RHR.Method != "night_median_mad:no_observation" {
		t.Fatalf("RHR evidence = %+v, want absent (no night), never the daily value", in.RHR)
	}

	nights := daysRange("2026-01-01", 36)
	seedNightsOn(t, db, nights...)
	for _, n := range nights {
		setNight(t, db, n, 60, 50)
	}
	setNight(t, db, "2026-02-05", 66, 50)

	in, err = db.BuildIllnessEvidenceInput("2026-02-05", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.RHR == nil || in.RHR.Status != "ok" || in.RHR.Method != "night_median_mad" {
		t.Fatalf("RHR evidence = %+v, want the night estimator ok", in.RHR)
	}
	if in.RHR.Value != 66 || in.RHR.Baseline != 60 || in.RHR.ZScore < 1.0 {
		t.Fatalf("RHR evidence = %+v, want 66 against 60, z >= 1", in.RHR)
	}
	if in.HRV == nil || in.HRV.Status != "ok" || in.HRV.Method != "night_median_mad" {
		t.Fatalf("HRV evidence = %+v", in.HRV)
	}
	if in.AutonomicPatternDays != 4 {
		t.Fatalf("AutonomicPatternDays = %d, want 4", in.AutonomicPatternDays)
	}
}

// A cohort that has not yet 7 baseline nights is absent with the reason, not silent and not a daily value.
func TestBuildIllnessEvidenceInput_CohortWarmingIsAReason(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	nights := daysRange("2026-01-28", 9) // wake dates 01-28..02-05: baseline nights D-29..D-7 = 3
	seedNightsOn(t, db, nights...)
	in, err := db.BuildIllnessEvidenceInput("2026-02-05", nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, m := range map[string]*health.MetricEvidenceInput{"rhr": in.RHR, "hrv": in.HRV} {
		if m == nil || m.Status != "warmup" || m.Method != "night_median_mad:cohort_warming" || m.Value != 0 {
			t.Fatalf("%s = %+v, want warmup with the cohort_warming reason", name, m)
		}
	}
}

func TestBuildIllnessEvidenceInput_DoesNotCountUnknownActivityAsProdromeDay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, d := range []string{"2026-02-02", "2026-02-03", "2026-02-04", "2026-02-05"} {
		_, err := db.pool.Exec(ctx, `
			INSERT INTO daily_scores (date, sustained_hr_load)
			VALUES ($1, 3.0)
			ON CONFLICT (date) DO UPDATE SET sustained_hr_load = excluded.sustained_hr_load
		`, d)
		if err != nil {
			t.Fatalf("seed load %s: %v", d, err)
		}
	}

	in, err := db.BuildIllnessEvidenceInput("2026-02-05", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.AutonomicPatternDays != 0 {
		t.Fatalf("AutonomicPatternDays = %d, want 0 when activity context is unknown", in.AutonomicPatternDays)
	}
}

// Apple's daily resting pulse (daily_scores.rhr_avg, resting_heart_rate points) no longer enters illness.
func TestBuildIllnessEvidenceInput_DailyRestingPulseDoesNotEnter(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start, err := time.Parse(isoDate, "2026-01-01")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		d := start.AddDate(0, 0, i).Format(isoDate)
		rhr := 60.0 + float64((i%5)-2)
		_, err := db.pool.Exec(ctx, `
			INSERT INTO daily_scores (date, rhr_avg)
			VALUES ($1, $2)
			ON CONFLICT (date) DO UPDATE SET rhr_avg = excluded.rhr_avg
		`, d, rhr)
		if err != nil {
			t.Fatalf("seed baseline %s: %v", d, err)
		}
	}
	var recordID int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO health_records (payload) VALUES ('{}') RETURNING id`).Scan(&recordID); err != nil {
		t.Fatalf("seed health record: %v", err)
	}
	_, err = db.pool.Exec(ctx, `
		INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality)
		VALUES ($1, 'resting_heart_rate', 'bpm', '2026-01-31 08:00:00 +0000', 70, 'test-watch', 'ok')
	`, recordID)
	if err != nil {
		t.Fatalf("seed metric point: %v", err)
	}

	in, err := db.BuildIllnessEvidenceInput("2026-01-31", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.RHR == nil || in.RHR.Status == "ok" || in.RHR.Value != 0 || strings.Contains(in.RHR.Method, "daily") || strings.Contains(in.RHR.Method, "metric_points") {
		t.Fatalf("RHR evidence = %+v, want no daily or metric_points estimator", in.RHR)
	}
}
