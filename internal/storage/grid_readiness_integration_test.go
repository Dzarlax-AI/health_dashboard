package storage

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// The grid pass (rule 4) stores, per date, exactly the morning readiness the
// briefing reader scores for that date, flags only today's row provisional,
// and writes the illness signal of today too.
func TestGridReadinessMatchesMorningReader(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	seedV5Fixture(t, db, today, 40, 0)
	from := gridDay(today, 3)
	if err := db.rebuildGridRange(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	scored := 0
	for back := 3; back >= 0; back-- {
		d := gridDay(today, back)
		data := db.rawMetricsFromDailyScoresAt(d, true)
		if data == nil {
			t.Fatalf("%s: no morning input", d)
		}
		want, err := db.morningReadinessProjection(ctx, data)
		if err != nil {
			t.Fatal(err)
		}
		var raw, display *int16
		var status, confidence, capReason string
		var components []string
		var provisional bool
		var receipt []byte
		var nightHR *float64
		if err := db.pool.QueryRow(ctx, `select raw_score, display_score, status, confidence, cap_reason, components,
			provisional, receipt, night_hr from grid_daily_readiness where date = $1`, d).Scan(
			&raw, &display, &status, &confidence, &capReason, &components, &provisional, &receipt, &nightHR); err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		if want.HasScore() {
			scored++
			if raw == nil || display == nil || int(*raw) != want.RawScore || int(*display) != want.DisplayScore {
				t.Fatalf("%s: stored %v/%v, reader %d/%d", d, raw, display, want.RawScore, want.DisplayScore)
			}
		} else if raw != nil || display != nil {
			t.Fatalf("%s: stored a score the reader does not have", d)
		}
		if status != want.Status || confidence != want.Confidence || capReason != want.CapReason ||
			!slices.Equal(components, append([]string{}, want.ComponentsPresent...)) {
			t.Fatalf("%s: stored %q %q %q %v, reader %+v", d, status, confidence, capReason, components, want)
		}
		if provisional != (back == 0) {
			t.Fatalf("%s: provisional = %v", d, provisional)
		}
		if nightHR == nil {
			t.Fatalf("%s: the night heart rate of the date is missing", d)
		}
		var in struct{ Date string }
		if err := json.Unmarshal(receipt, &in); err != nil || in.Date != d {
			t.Fatalf("%s: receipt date %q, %v", d, in.Date, err)
		}
		if _, ok := illnessRow(t, db, d); !ok {
			t.Fatalf("%s: no illness row", d)
		}
	}
	if scored == 0 {
		t.Fatal("no date scored: the comparison is vacuous")
	}
	// Outside the rebuilt range nothing is written.
	var outside int
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_daily_readiness where date < $1`, from).Scan(&outside); err != nil || outside != 0 {
		t.Fatalf("rows outside the range = %d, %v", outside, err)
	}
}

// TestGridReadinessBatchMatchesPerDate rebuilds a range long enough for the
// shared night read and load memo, then the same range date by date without
// them, and requires identical readiness and illness rows.
func TestGridReadinessBatchMatchesPerDate(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	seedV5Fixture(t, db, today, 40, 0)
	from := gridDay(today, 20)
	if daysBetween(from, today) < gridNightBatchMinDays {
		t.Fatal("range too short for the batch path")
	}
	snapshot := func() (string, string) {
		var r, i string
		if err := db.pool.QueryRow(ctx, `select coalesce(string_agg(concat_ws('|', date, raw_score, display_score, status, confidence, cap_reason,
			present_weight, components::text, night_hr, night_hrv, night_hrv_quality, latest_night_hr::text, latest_night_hrv::text,
			receipt::text, provisional), E'\n' order by date), '') from grid_daily_readiness`).Scan(&r); err != nil {
			t.Fatal(err)
		}
		if err := db.pool.QueryRow(ctx, `select coalesce(string_agg(concat_ws('|', date, confidence, pattern, suspicion::text), E'\n' order by date), '')
			from grid_daily_illness`).Scan(&i); err != nil {
			t.Fatal(err)
		}
		return r, i
	}
	if err := db.rebuildGridRange(ctx, from, today); err != nil {
		t.Fatal(err)
	}
	batchR, batchI := snapshot()
	if strings.Count(batchR, "\n") < 20 {
		t.Fatalf("batch pass wrote too few readiness rows:\n%s", batchR)
	}
	gridNightBatchEnabled = false
	defer func() { gridNightBatchEnabled = true }()
	for d := from; d <= today; d = addDaysText(d, 1) {
		if err := db.rebuildGridRange(ctx, d, d); err != nil {
			t.Fatal(err)
		}
	}
	perR, perI := snapshot()
	if batchR != perR {
		t.Fatalf("readiness differs:\nbatch:\n%s\nper date:\n%s", batchR, perR)
	}
	if batchI != perI {
		t.Fatalf("illness differs:\nbatch:\n%s\nper date:\n%s", batchI, perI)
	}
}
