package storage

import (
	"context"
	"math"
	"testing"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

const loadDay = "2026-02-05"

func setZThreshold(t *testing.T, db *DB, v string) {
	t.Helper()
	_, err := db.pool.Exec(context.Background(), `INSERT INTO settings(key,value) VALUES ('energy.z_threshold',$1)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, v)
	if err != nil {
		t.Fatal(err)
	}
}

func seedLoadRow(t *testing.T, db *DB, day string) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO daily_scores (date, sustained_hr_load) VALUES ($1, 1.0)
		ON CONFLICT (date) DO UPDATE SET sustained_hr_load = 1.0`, day); err != nil {
		t.Fatal(err)
	}
}

// seedLoadHistory stores a measured load of 1.0 on the n dates before day: the history the personal
// illness load thresholds (illness_hr_load_v2) need.
func seedLoadHistory(t *testing.T, db *DB, day string, n int) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO daily_scores (date, sustained_hr_load)
		SELECT to_char($1::date - g, 'YYYY-MM-DD'), 1.0 FROM generate_series(1, $2) g
		ON CONFLICT (date) DO UPDATE SET sustained_hr_load = 1.0`, day, n); err != nil {
		t.Fatal(err)
	}
}

// A fully covered day with a known reference-scale load (8 scored hours at z=3,
// threshold 0.5 -> 20 z-hours over 8 hours, 37.5 on the 15-hour scale of stress
// formula 4) is ok and carries that load.
func TestIllnessLoadReferenceScaleOnCoveredDay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedAwakeHRForLoad(t, db, daysRange("2026-01-05", 28), []string{loadDay}, 69, 8)
	seedLoadRow(t, db, loadDay)
	seedLoadHistory(t, db, loadDay, 20)
	got := db.sustainedHRLoadEvidence(loadDay)
	if got.Status != "ok" || math.Abs(got.Value-37.5) > 1e-6 || got.Unit != "z-hours" {
		t.Fatalf("evidence = %+v, want ok 37.5 z-hours", got)
	}
	// History of loads 1.0: the personal thresholds stay at their floors.
	if got.LoadMildThreshold == nil || *got.LoadMildThreshold != 1.5 || got.LoadStrongThreshold == nil || *got.LoadStrongThreshold != 2.0 {
		t.Fatalf("thresholds %v / %v, want floors 1.5 / 2.0", got.LoadMildThreshold, got.LoadStrongThreshold)
	}
}

// Fewer than 20 measured dates of history: no personal threshold, the load is warming up (no signal), not
// judged against the fixed numbers (rule 7: a thinner history never adds a signal).
func TestIllnessLoadShortHistoryIsWarmup(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedAwakeHRForLoad(t, db, daysRange("2026-01-05", 28), []string{loadDay}, 69, 8)
	seedLoadRow(t, db, loadDay)
	seedLoadHistory(t, db, loadDay, 19)
	if got := db.sustainedHRLoadEvidence(loadDay); got.Status != "warmup" || got.Value != 0 {
		t.Fatalf("evidence = %+v, want warmup", got)
	}
}

// Provenance: the day is written while the tenant threshold is 1.5, then the
// setting is restored to 0.5. The stored number (12 z-hours over 8 hours, 22.5 on the
// 15-hour scale) must not be mistaken for a reference-scale load; the reader must see the
// real reference load (37.5).
func TestIllnessLoadIgnoresCurrentThresholdAsProvenance(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedAwakeHRForLoad(t, db, daysRange("2026-01-05", 28), []string{loadDay}, 69, 8)
	ensureDailyRow(t, db, loadDay)
	seedLoadHistory(t, db, loadDay, 20)
	setZThreshold(t, db, "1.5")
	if _, err := db.UpsertSustainedHRLoadForDate(loadDay, time.UTC); err != nil {
		t.Fatal(err)
	}
	var stored float64
	if err := db.pool.QueryRow(context.Background(), `SELECT sustained_hr_load FROM daily_scores WHERE date=$1`, loadDay).Scan(&stored); err != nil || math.Abs(stored-22.5) > 1e-6 {
		t.Fatalf("stored load = %v (%v), want 22.5", stored, err)
	}
	setZThreshold(t, db, "0.5")
	got := db.sustainedHRLoadEvidence(loadDay)
	if got.Status != "ok" || math.Abs(got.Value-37.5) > 1e-6 {
		t.Fatalf("evidence = %+v, want reference load 37.5 regardless of the stored 22.5", got)
	}
}

// Writer coverage gate is shared: 4 covered hours is not measurable.
func TestIllnessLoadPartiallyCoveredDayIsStale(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	seedAwakeHRForLoad(t, db, daysRange("2026-01-05", 28), []string{loadDay}, 69, 4)
	seedLoadRow(t, db, loadDay)
	if got := db.sustainedHRLoadEvidence(loadDay); got.Status == "ok" {
		t.Fatalf("partially covered day classified ok: %+v", got)
	}
}

// A well-covered day whose newest baseline observation is 15 days old must
// not produce ok load, even though the writer still computes it (warmup).
func TestIllnessLoadStaleAwakeBaselineIsNotOK(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	// Baseline days 15..22 days before loadDay; nothing newer.
	seedAwakeHRForLoad(t, db, daysRange("2026-01-14", 8), []string{loadDay}, 69, 8)
	bl, ok := db.PersonalBaseline(loadDay, ChannelHRAwake, 30, time.UTC)
	if !ok || bl.State != CalibrationWarmup || bl.SampleCount < 7 || bl.NewestAge <= baselineStaleAge {
		t.Fatalf("fixture must be a stale warmup baseline, got ok=%v %+v", ok, bl)
	}
	seedLoadRow(t, db, loadDay)
	if got := db.sustainedHRLoadEvidence(loadDay); got.Status != "stale" {
		t.Fatalf("stale baseline load status = %s, want stale", got.Status)
	}
}

// Decision-journal capture must agree with the stored row: a gated day is
// NULL in both, a genuinely measured zero is 0 in both.
func TestDecisionCaptureMatchesStoredLoad(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const measured, gated = "2026-02-05", "2026-02-06"
	seedAwakeHRForLoad(t, db, daysRange("2026-01-05", 28), []string{measured}, 60, 8) // z=0: measured zero
	for _, d := range []string{measured, gated} {
		ensureDailyRow(t, db, d)
		if _, err := db.UpsertSustainedHRLoadForDate(d, time.UTC); err != nil {
			t.Fatal(err)
		}
	}
	for day, want := range map[string]*float64{measured: ptr(0), gated: nil} {
		var stored, captured *float64
		if err := db.pool.QueryRow(ctx, `SELECT sustained_hr_load FROM daily_scores WHERE date=$1`, day).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if err := db.pool.QueryRow(ctx, `SELECT (result->>'load')::float8 FROM hdbt_decision_inputs
			WHERE metric='stress_signals' AND decision_key=$1 ORDER BY captured_at DESC LIMIT 1`, day).Scan(&captured); err != nil {
			t.Fatalf("%s: capture missing: %v", day, err)
		}
		if (stored == nil) != (want == nil) || (captured == nil) != (want == nil) ||
			(want != nil && (*stored != *want || *captured != *want)) {
			t.Fatalf("%s: stored=%v captured=%v want=%v", day, stored, captured, want)
		}
	}
}

func ensureDailyRow(t *testing.T, db *DB, day string) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO daily_scores (date) VALUES ($1) ON CONFLICT DO NOTHING`, day); err != nil {
		t.Fatal(err)
	}
}

func ptr(v float64) *float64 { return &v }

// The shared stress macro (Go writer and dbt replay) distinguishes "no series"
// (NULL) from a measured zero.
func TestStressMacroLoadNullForEmptySeries(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	for name, c := range map[string]struct {
		hourZ any
		null  bool
		want  float64
	}{
		"nil series":   {nil, true, 0},
		"empty series": {[]float64{}, true, 0},
		"measured 0":   {[]float64{0.1, 0.2}, false, 0},
		// stress formula 4: (2.5 + 2.5) / 2 scored hours * 15
		"measured": {[]float64{3, 3}, false, 37.5},
		// a NaN hour is not scored: the same mean excess over one hour
		"gap": {[]float64{3, math.NaN()}, false, 37.5},
	} {
		var load *float64
		var flags []string
		if err := db.pool.QueryRow(context.Background(), dbtmetrics.BriefingStressSignalsSQL(), c.hourZ, 0.5, nil, nil, nil, nil, nil).Scan(&load, &flags); err != nil {
			t.Fatal(name, err)
		}
		if (load == nil) != c.null || (load != nil && *load != c.want) {
			t.Fatalf("%s: load=%v", name, load)
		}
	}
}

func TestLoadFixtureExercisesProdrome(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	load := &health.MetricEvidenceInput{Status: "ok", Value: health.IllnessLoadStrong, ActivityContext: "normal"}
	in := health.IllnessEvidenceInput{RHR: &health.MetricEvidenceInput{Status: "ok", ZScore: 1}, SustainedHRLoad: load, AutonomicPatternDays: 2}
	got, err := db.classifyIllness(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got.Pattern != health.IllnessPatternAutonomicProdrome {
		t.Fatalf("pattern = %q", got.Pattern)
	}
}

func TestSleepDisruptionFreshness(t *testing.T) {
	vals := []float64{7, 7.5, 6.5, 8, 7, 6, 7.2}
	cur := 7.1
	for _, c := range []struct{ newest, want string }{{"2026-02-01", "ok"}, {"2026-01-31", "stale"}, {"", "ok"}} {
		got := localShadowSleepDisruption("2026-02-15", &cur, sleepBaseline{Values: vals, Newest: c.newest})
		if got.Status != c.want {
			t.Errorf("newest %q: %s want %s", c.newest, got.Status, c.want)
		}
	}
}

// Same sparse history through both readers: nothing newer than 15 days.
// 15 dates in the 30-day window (above the 14-date minimum of daily_median_mad), newest 15 days old: stale, not warmup.
func TestSleepFreshnessBothReaders(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	for i, d := range daysRange("2026-01-07", 15) {
		if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, sleep_total) VALUES ($1,$2)`, d, 6.0+float64(i%4)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, sleep_total) VALUES ('2026-02-05', 7)`); err != nil {
		t.Fatal(err)
	}
	if got := db.dailyScoreMetricEvidenceDetached("2026-02-05", "sleep_total", "sleep_total", "hr"); got.Status != "stale" {
		t.Fatalf("default reader status = %s, want stale", got.Status)
	}
	rows, err := db.pool.Query(ctx, `SELECT date, sleep_total FROM daily_scores WHERE date < '2026-02-05' ORDER BY date DESC`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var base sleepBaseline
	for rows.Next() {
		var d string
		var v float64
		if err := rows.Scan(&d, &v); err != nil {
			t.Fatal(err)
		}
		base.Values = append(base.Values, v)
		if d > base.Newest {
			base.Newest = d
		}
	}
	cur := 7.0
	if got := localShadowSleepDisruption("2026-02-05", &cur, base); got.Status != "stale" {
		t.Fatalf("supplied-evidence reader status = %s, want stale", got.Status)
	}
}
