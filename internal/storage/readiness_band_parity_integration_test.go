package storage

import (
	"context"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// Every integer score must get the same band from the dbt macro
// (readiness_band_v1, which readiness_score_v1 uses) and from the Go
// health.ReadinessBand mapping that Go-only callers use.
func TestReadinessBandMacroMatchesGoForEveryScore(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	rows, err := db.pool.Query(ctx, `select s, `+dbtmetrics.ReadinessBandSQL("s")+` from generate_series(0,100) s order by s`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var score int
		var band string
		if err := rows.Scan(&score, &band); err != nil {
			t.Fatal(err)
		}
		if want := health.ReadinessBand(score); band != want {
			t.Errorf("score %d: macro band %q, Go band %q", score, band, want)
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen != 101 {
		t.Fatalf("expected 101 scores, got %d", seen)
	}
}
