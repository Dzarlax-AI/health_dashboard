package storage

import (
	"context"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func cand(src string, n int, status string, z float64) evidenceCandidate {
	return evidenceCandidate{in: &health.MetricEvidenceInput{Status: status, ZScore: z}, n: n, source: src}
}

func TestSelectEvidenceByQuality(t *testing.T) {
	// Larger z must not win: the channel estimator is kept on ties.
	if got := selectEvidenceByQuality(cand(evidenceSourceDaily, 30, "ok", 2.5), cand(evidenceSourceChannel, 30, "ok", 0.2)); got.source != evidenceSourceChannel {
		t.Fatalf("tie on quality picked %s (max-z bias)", got.source)
	}
	// More baseline samples wins.
	if got := selectEvidenceByQuality(cand(evidenceSourceDaily, 30, "ok", 0.1), cand(evidenceSourceChannel, 12, "ok", 3)); got.source != evidenceSourceDaily {
		t.Fatalf("deeper baseline not picked")
	}
	if got := selectEvidenceByQuality(cand(evidenceSourceDaily, 8, "ok", 3), cand(evidenceSourceChannel, 9, "ok", 0)); got.source != evidenceSourceChannel {
		t.Fatalf("deeper channel baseline not picked")
	}
	// ok beats warmup/stale/missing regardless of z.
	if got := selectEvidenceByQuality(cand(evidenceSourceDaily, 7, "ok", 0), cand(evidenceSourceChannel, 30, "warmup", 5)); got.source != evidenceSourceDaily {
		t.Fatalf("ok daily should beat warmup channel")
	}
	// Both unusable: the stale one is surfaced, never an ok.
	if got := selectEvidenceByQuality(cand(evidenceSourceDaily, 0, "missing", 0), cand(evidenceSourceChannel, 9, "stale", 0)); got.in.Status != "stale" {
		t.Fatalf("status = %s", got.in.Status)
	}
}

func TestChannelEvidenceStaleBaselineNeverOK(t *testing.T) {
	bl := func(state CalibrationState, n int, age time.Duration) PersonalBaselineResult {
		return PersonalBaselineResult{Median: 60, MADSD: 3, SampleCount: n, NewestAge: age, State: state}
	}
	cases := []struct {
		name string
		bl   PersonalBaselineResult
		want string
	}{
		{"steady", bl(CalibrationSteady, 20, 24*time.Hour), "ok"},
		{"warmup short", bl(CalibrationWarmup, 5, 24*time.Hour), "warmup"},
		{"stale old", bl(CalibrationWarmup, 20, 15*24*time.Hour), "stale"},
	}
	for _, c := range cases {
		if got := channelEvidenceFromBaseline(c.bl, 70, "m", "u").Status; got != c.want {
			t.Errorf("%s: %s want %s", c.name, got, c.want)
		}
	}
}

func TestDailyEvidenceStaleBaselineNeverOK(t *testing.T) {
	// Newest baseline day: 14 days before is fresh, 15 is stale.
	for _, c := range []struct{ newest, want string }{{"2026-02-01", "ok"}, {"2026-01-31", "stale"}} {
		in := dailyEvidenceFromBaseline("2026-02-15", "m", "u", "daily_scores", 70, 60, 3, 20, c.newest, true)
		if in.Status != c.want {
			t.Errorf("newest %s: %s want %s", c.newest, in.Status, c.want)
		}
	}
}

func TestSustainedHRLoadEvidenceStaleFlagIsNotOK(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, sustained_hr_load, stress_flags) VALUES ('2026-02-05', 0, ARRAY['stale_stress'])`)
	if err != nil {
		t.Fatal(err)
	}
	if got := db.sustainedHRLoadEvidence("2026-02-05"); got.Status != "stale" {
		t.Fatalf("stale day load status = %s, want stale", got.Status)
	}
	_, err = db.pool.Exec(ctx, `INSERT INTO daily_scores (date, sustained_hr_load) VALUES ('2026-02-06', 0.3)`)
	if err != nil {
		t.Fatal(err)
	}
	if got := db.sustainedHRLoadEvidence("2026-02-06"); got.Status != "ok" {
		t.Fatalf("measured day status = %s, want ok", got.Status)
	}
}

func TestSustainedHRLoadEvidenceIgnoresTenantZThreshold(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := db.pool.Exec(ctx, `INSERT INTO settings(key,value) VALUES ('energy.z_threshold','1.5') ON CONFLICT(key) DO UPDATE SET value=excluded.value`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, sustained_hr_load) VALUES ('2026-02-05', 3.0)`); err != nil {
		t.Fatal(err)
	}
	// The stored 3.0 was built at threshold 1.5, a different scale than the
	// illness thresholds. With no hourly series to rebuild it at the
	// reference threshold it must not be compared as-is.
	if got := db.sustainedHRLoadEvidence("2026-02-05"); got.Status == "ok" {
		t.Fatalf("load built at non-reference threshold classified ok: %+v", got)
	}
}

func TestGatedLoadWritesNullNotZero(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, sustained_hr_load) VALUES ('2026-02-05', 3.0)`); err != nil {
		t.Fatal(err)
	}
	res := SustainedHRLoadResult{Flags: []string{"stale_stress"}, Gated: true}
	if err := db.writeSustainedHRLoadRow("2026-02-05", res); err != nil {
		t.Fatal(err)
	}
	var v *float64
	if err := db.pool.QueryRow(ctx, `SELECT sustained_hr_load FROM daily_scores WHERE date='2026-02-05'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != nil {
		t.Fatalf("gated day stored load %v, want NULL", *v)
	}
}
