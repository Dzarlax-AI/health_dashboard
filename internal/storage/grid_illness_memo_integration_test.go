package storage

import (
	"context"
	"testing"
	"time"
)

// Stage 6д: inside a grid pass the awake heart-rate baseline reads each awake
// window once and evaluates the union of the windows' hour values. The
// result equals the plain read of all windows together, and windows that put
// points into one hour fall back to that plain read.
func TestGridAwakeBaselineMemoMatchesPlainRead(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	from := gridDay(today, 45)
	// Day heart rate every 2 minutes, 08:00-20:00 UTC, varying by day and hour;
	// some hours thin enough to be uncovered.
	gridExec(t, db, `with rec as (insert into health_records(automation_name,content_type,payload)
		values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select 'heart_rate', to_char(ts,'YYYY-MM-DD HH24:MI:SS')||' +0000','Apple Watch','count/min',
		       60 + (extract(day from ts)::int % 9) + (extract(hour from ts)::int % 5) + (extract(minute from ts)::int % 3),
		       'live','ok', rec.id
		from rec cross join generate_series($1::timestamp + interval '8 hours', $2::timestamp + interval '20 hours', interval '2 minutes') ts
		where extract(hour from ts) between 8 and 19
		  and not (extract(hour from ts) = 13 and extract(minute from ts) >= 16)`, from, today)
	analyzeV5(t, db)
	loc := time.UTC
	bctx, err := db.withGridNightBatch(ctx, gridDay(today, 20), today)
	if err != nil {
		t.Fatal(err)
	}
	if gridBatchFor(bctx, db) == nil {
		t.Fatal("no pass batch")
	}
	eligible := 0
	for back := 20; back >= 0; back-- {
		d := gridDay(today, back)
		plain, plainOK, err := db.PersonalBaselineContext(ctx, d, ChannelHRAwake, 30, loc)
		if err != nil {
			t.Fatal(err)
		}
		memo, memoOK, err := db.PersonalBaselineContext(bctx, d, ChannelHRAwake, 30, loc)
		if err != nil {
			t.Fatal(err)
		}
		if plain != memo || plainOK != memoOK {
			t.Fatalf("%s: plain %+v %v, memo %+v %v", d, plain, plainOK, memo, memoOK)
		}
		if plainOK {
			eligible++
		}
	}
	if eligible == 0 {
		t.Fatal("fixture gave no eligible baseline")
	}
	batch := gridBatchFor(bctx, db)
	if len(batch.windows) < 30 {
		t.Fatalf("memo holds %d windows, want the whole span", len(batch.windows))
	}
	// Two windows sharing an hour are not a disjoint union: the plain read.
	lo := gridDay(today, 3) + " 08:00:00 +0000"
	hi := gridDay(today, 3) + " 12:30:00 +0000"
	lo2 := gridDay(today, 3) + " 12:00:00 +0000"
	hi2 := gridDay(today, 3) + " 15:00:00 +0000"
	if _, _, ok, err := db.awakeBaselineFromWindows(bctx, []string{lo, lo2}, []string{hi, hi2}); err != nil || ok {
		t.Fatalf("overlapping windows: ok=%v err=%v, want the plain read", ok, err)
	}
	if _, _, ok, err := db.awakeBaselineFromWindows(bctx, []string{lo}, []string{hi}); err != nil || !ok {
		t.Fatalf("one window: ok=%v err=%v", ok, err)
	}
}
