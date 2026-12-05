package storage

import (
	"context"
	"slices"
	"testing"
	"time"
)

// The survivor of an equivalent group never prefers a rendering before the
// plausible cutoff over one on or after it; groups wholly after the cutoff keep
// the existing "+0100 copy survives" rule.
func TestInstantDedupSurvivorNeverPrefersPreCutoffRendering(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	july := time.Date(2026, 7, 3, 0, 0, 0, 0, time.UTC)
	seedPreV26Rows(t, db,
		// Straddles the cutoff: the lexically earliest rendering is pre-cutoff.
		dedupSeedRow{"active_energy", "1999-12-31 23:30:00 +0100", dedupWatch, 0.5, time.Time{}},
		dedupSeedRow{"active_energy", "2000-01-01 00:30:00 +0200", dedupWatch, 0.5, july},
		// Wholly after the cutoff: unchanged rule, the +0100 copy survives.
		dedupSeedRow{"active_energy", "2021-03-16 19:06:32 +0100", dedupWatch, 1.25, time.Time{}},
		dedupSeedRow{"active_energy", "2021-03-16 20:06:32 +0200", dedupWatch, 1.25, july},
	)
	for _, window := range [][2]string{{"1999-12-30", "2000-01-02"}, {"2021-03-15", "2021-03-17"}} {
		r := runDedup(t, db, InstantDedupOptions{Apply: true, Metrics: []string{"active_energy"}, From: window[0], To: window[1]})
		if r.RowsDeleted != 1 {
			t.Fatalf("window %v deleted %d, want 1", window, r.RowsDeleted)
		}
	}
	rows, err := db.pool.Query(context.Background(), `SELECT date FROM metric_points WHERE metric_name='active_energy' ORDER BY date`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var left []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		left = append(left, d)
	}
	want := []string{"2000-01-01 00:30:00 +0200", "2021-03-16 19:06:32 +0100"}
	if !slices.Equal(left, want) {
		t.Fatalf("survivors = %v, want %v", left, want)
	}
}
