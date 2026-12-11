package storage

import (
	"encoding/json"
	"testing"
	"time"
)

// Readiness history gaps (science audit stage 5): the maintenance span reads the day series once; a gap date's
// receipt (its predecessor over the window clipped at d-31) is built from that read plus a night read of exactly
// [d-31, d]. The inputs must equal those of the former per-gap read, so receipt hashes do not change.
func TestReadinessHistoryGapInputsFromOneRead(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	// Two recorded stretches with a 20-day break between them, and some single empty days inside.
	seedV5Fixture(t, db, "2036-02-10", 45, 0)
	seedV5Fixture(t, db, "2036-04-10", 40, 0)
	for _, d := range []string{"2036-01-20", "2036-01-27", "2036-03-15", "2036-03-22", "2036-03-23"} {
		for _, q := range []string{`delete from metric_points where substring(date,1,10)=$1`, `delete from completed_night_sleep where wake_date=$1`,
			`delete from daily_scores where date=$1`} {
			if _, err := db.pool.Exec(ctx, q, d); err != nil {
				t.Fatal(err)
			}
		}
	}
	from, to := "2036-01-05", "2036-04-10"
	readFrom := subtractDays(from, readinessHistoryWindowDays+1)
	hrvMap, rhrMap, sleepMap, err := db.readinessSourceMaps(ctx, readFrom, to)
	if err != nil {
		t.Fatal(err)
	}
	nights, err := db.readinessNights(ctx, readFrom, to) // only to find the data dates
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, d := range readinessNightDataDates(sleepMap, nights, "", to) {
		has[d] = true
	}
	var gaps []string
	for d := from; d <= to; d = subtractDays(d, -1) {
		if has[d] {
			continue
		}
		for back := 1; back <= readinessHistoryWindowDays+1; back++ {
			if has[subtractDays(d, back)] {
				gaps = append(gaps, d)
				break
			}
		}
	}
	if len(gaps) < 20 {
		t.Fatalf("fixture has %d gaps", len(gaps))
	}
	var perGapRead, oneRead time.Duration
	for _, d := range gaps {
		start := time.Now()
		lo := subtractDays(d, readinessHistoryWindowDays+1)
		h, r, sl, err := db.readinessSourceMaps(ctx, lo, d)
		if err != nil {
			t.Fatal(err)
		}
		n, err := db.readinessNights(ctx, lo, d)
		if err != nil {
			t.Fatal(err)
		}
		old := readinessHistoryInputsWithin(1, lo, d, h, r, sl, n)
		perGapRead += time.Since(start)
		start = time.Now()
		got := readinessHistoryInputsWithin(1, lo, d, hrvMap, rhrMap, sleepMap, n)
		oneRead += time.Since(start)
		a, _ := json.Marshal(old)
		b, _ := json.Marshal(got)
		if string(a) != string(b) || len(got) != 1 {
			t.Fatalf("gap %s: inputs differ\nper-gap read %s\none read     %s", d, a, b)
		}
	}
	start := time.Now()
	if err := db.rebuildMaintenanceDependenciesRange(ctx, from, to, "UTC"); err != nil {
		t.Fatal(err)
	}
	t.Logf("range rebuild %v", time.Since(start))
	t.Logf("%d gaps: per-gap reads %v, inputs from the span's day series %v", len(gaps), perGapRead, oneRead)
}
