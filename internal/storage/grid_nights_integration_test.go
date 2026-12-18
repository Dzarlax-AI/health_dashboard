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

// A row written before its night arrived is not an answer: the monitor, its
// series and the sleep tile compute until the pass has read the night. The tile
// also never takes an older night across dates the pass has not written.
func TestStoredNightsGiveWayToLateNights(t *testing.T) {
	for name, back := range map[string]int{"last night synced after the pass": 0, "settled night arrived late": 10} {
		t.Run(name, func(t *testing.T) {
			db, cleanup, today := gridReadSetup(t)
			defer cleanup()
			ctx := context.Background()
			late := gridDay(today, back)
			seedV5Fixture(t, db, today, 40, 0)
			// Set the late night aside, as if it had not been synced yet.
			for _, table := range []string{"completed_night_sleep", "completed_sleep_episode"} {
				gridExec(t, db, "create table late_"+table+" as select * from "+table+" where wake_date=$1", late)
				defer gridExec(t, db, "drop table late_"+table)
				gridExec(t, db, "delete from "+table+" where wake_date=$1", late)
			}
			if err := db.rebuildGridRange(ctx, gridDay(today, 39), today); err != nil {
				t.Fatal(err)
			}
			from := gridDay(today, 30)
			count := func() int {
				t.Helper()
				series, err := db.StoredNightSeriesContext(ctx, from, today)
				if err != nil {
					t.Fatal(err)
				}
				return len(series.nights)
			}
			if _, ok, err := db.storedNightRange(ctx, from, today); err != nil || !ok || count() != 30 {
				t.Fatalf("before the night: covered %v, %d nights, %v", ok, count(), err)
			}
			for _, table := range []string{"completed_night_sleep", "completed_sleep_episode"} {
				gridExec(t, db, "insert into "+table+" select * from late_"+table)
			}
			start, err := db.settleGridDirty(ctx, []string{late}, today)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, ok, err := db.StoredLatestSleepNight(ctx); err != nil || ok != (back > 0) {
				t.Fatalf("tile served from stored rows: %v, %v", ok, err)
			}
			if n := count(); n != 31 {
				t.Fatalf("after the night: %d nights, want 31", n)
			}
			if err := db.rebuildGridRange(ctx, start, today); err != nil {
				t.Fatal(err)
			}
			// The pass serves last night again; a settled date keeps its old row,
			// so its window is computed until a full rebuild.
			if _, ok, err := db.storedNightRange(ctx, from, today); err != nil || ok != (back == 0) || count() != 31 {
				t.Fatalf("after the pass: covered %v, %d nights, %v", ok, count(), err)
			}
		})
	}
}

func TestStoredLatestSleepNightNeedsEveryDateSince(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	seedV5Fixture(t, db, today, 12, 0)
	if err := db.rebuildGridRange(ctx, gridDay(today, 11), today); err != nil {
		t.Fatal(err)
	}
	if _, d, ok, err := db.StoredLatestSleepNight(ctx); err != nil || !ok || d != today {
		t.Fatalf("complete rows: %s %v %v", d, ok, err)
	}
	gridExec(t, db, `update grid_daily_nights set sleep_hours=null where date >= $1`, gridDay(today, 3))
	if _, d, ok, err := db.StoredLatestSleepNight(ctx); err != nil || !ok || d != gridDay(today, 4) {
		t.Fatalf("nights without sleep: %s %v %v", d, ok, err)
	}
	gridExec(t, db, `delete from grid_daily_nights where date=$1`, gridDay(today, 2))
	if _, _, ok, err := db.StoredLatestSleepNight(ctx); err != nil || ok {
		t.Fatalf("a date without a row was skipped: %v %v", ok, err)
	}
}
