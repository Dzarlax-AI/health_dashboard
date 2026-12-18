package storage

import (
	"context"
	"testing"
)

// A stored row serves a reader only while it describes the night the reader
// sees; otherwise the reader computes from the points.
func TestStoredNightRowsGiveWayToComputation(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	seedV5Fixture(t, db, today, 40, 0)
	if err := db.rebuildGridRange(ctx, gridDay(today, 39), today); err != nil {
		t.Fatal(err)
	}
	from := gridDay(today, 30)
	covered := func(want bool, why string) {
		t.Helper()
		if _, ok, err := db.storedNightRange(ctx, from, today); err != nil || ok != want {
			t.Fatalf("%s: covered %v, want %v (%v)", why, ok, want, err)
		}
	}
	covered(true, "built range")
	yesterday := gridDay(today, 1)
	gridExec(t, db, `update grid_daily_nights set provisional=true where date=$1`, yesterday)
	covered(false, "yesterday still holds its preliminary row")
	gridExec(t, db, `update grid_daily_nights set provisional=false where date=$1`, yesterday)
	gridExec(t, db, `delete from grid_daily_nights where date=$1`, gridDay(today, 5))
	covered(false, "a date without a row")
	series, err := db.StoredNightSeriesContext(ctx, from, today)
	if err != nil || series.stored != nil || series.Observation(today, "hr") == nil {
		t.Fatalf("uncovered range was not computed: %v", err)
	}

	_, night, err := db.morningReportNight(ctx, today, today)
	if err != nil || night == nil {
		t.Fatal(err)
	}
	if e, err := db.readStoredEpisode(ctx, today, completedNightKey(*night)); err != nil || e == nil {
		t.Fatalf("episode of the stored night version not served: %v", err)
	}
	night.InputHash = "later"
	if e, err := db.readStoredEpisode(ctx, today, completedNightKey(*night)); err != nil || e != nil {
		t.Fatalf("episode of another night version served: %v", err)
	}
}
