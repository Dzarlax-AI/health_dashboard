package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"health-receiver/internal/health"
	"math"
	"testing"
	"time"
)

// The grid pass stores the SRI of each date anchored at that date, equal to the
// live computation anchored there, and the balance snapshots of the unsettled
// dates; the readers then only select (grid rule 6).
func TestGridSleepStoredRows(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	t.Setenv("REPORT_TZ", "UTC")
	ctx := context.Background()
	d := func(back int) string { return gridDay(today, back) }
	id := insertTestRawRecord(t, db, "grid-sleep")
	point := func(stamp, source string, hours float64) {
		t.Helper()
		gridExec(t, db, `insert into metric_points(health_record_id,metric_name,units,date,qty,source,quality)
			values($1,'sleep_total','hr',$2,$3,$4,'ok')`, id, stamp, hours, source)
	}
	for back := 22; back >= 1; back-- {
		if back == 9 { // a missing night breaks the pair chain
			continue
		}
		// Start drifts 7 minutes a day. 5.075 h is 304.5 minutes in its text
		// form but 304.49999 as the exact REAL: the minutes round alike only
		// when both readers use the text form.
		start := 22*60 + 7*(back%5)
		point(fmt.Sprintf("%s %02d:%02d:30 +0100", d(back), start/60, start%60), "Apple Watch", []float64{7.3, 5.075, 7.31}[back%3])
		if back%4 == 0 { // a second device on some nights
			point(fmt.Sprintf("%s 23:10:00 +0100", d(back)), "RingConn", 6.9)
		}
	}
	point(d(3)+" 00:00:00 +0100", "Apple Watch", 9) // midnight summary: excluded
	point(d(4)+"T23:00:00+01:00", "Apple Watch", 5) // not the canonical form: excluded
	point(d(5), "Apple Watch", 5)                   // a bare date: excluded, never cast
	point(d(6)+" 25:10:00 +0100", "Apple Watch", 5)
	point(d(7)+" 24:00:00 +0100", "Apple Watch", 5)       // PostgreSQL accepts 24:00, Go does not
	point(d(8)+" 23:59:60 +0100", "Apple Watch", 5)       // a leap second: Go rejects it       // an invalid clock: excluded
	point(d(2)+" 13:20:15.250 +0100", "Apple Watch", 1.5) // fractional seconds count, as in Go

	// Before the pass the balance reader computes without saving.
	if _, err := db.SleepDurationBalanceForDisplay(ctx, today, time.Now()); err != nil {
		t.Fatal(err)
	}
	var snapshots int
	if err := db.pool.QueryRow(ctx, `select count(*) from sleep_duration_balance_snapshot`).Scan(&snapshots); err != nil || snapshots != 0 {
		t.Fatalf("a read saved %d snapshots (%v)", snapshots, err)
	}

	if err := db.rebuildGridSleep(ctx, d(12), today); err != nil {
		t.Fatal(err)
	}
	for back := 12; back >= 0; back-- {
		var sri *float64
		var nights int
		var provisional bool
		if err := db.pool.QueryRow(ctx, `select sri::float8, sri_nights, provisional from grid_daily_sleep where date=$1`, d(back)).Scan(&sri, &nights, &provisional); err != nil {
			t.Fatalf("%s: %v", d(back), err)
		}
		anchor, _ := time.Parse(time.DateOnly, d(back))
		want, wantNights, ok := db.computeSRIAtMode(gridSRIWindowDays, anchor.Add(12*time.Hour), false)
		if nights != wantNights || (sri != nil) != ok || (ok && math.Abs(*sri-want) > 1e-3) {
			t.Fatalf("%s: stored %v/%d, live %.4f/%d ok=%v", d(back), sri, nights, want, wantNights, ok)
		}
		if provisional != (back == 0) {
			t.Fatalf("%s: provisional = %v", d(back), provisional)
		}
	}
	var outside int
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_daily_sleep where date < $1 or date > $2`, d(12), today).Scan(&outside); err != nil || outside != 0 {
		t.Fatalf("rows outside the range: %d (%v)", outside, err)
	}

	// The briefing reads the stored row; without it today is computed alike.
	stored, storedNights, storedOK := db.briefingSRI(today)
	gridExec(t, db, `delete from grid_daily_sleep where date=$1`, today)
	live, liveNights, liveOK := db.briefingSRI(today)
	if storedOK != liveOK || storedNights != liveNights || math.Abs(stored-live) > 1e-3 || !storedOK {
		t.Fatalf("briefing SRI stored %.4f/%d/%v, live %.4f/%d/%v", stored, storedNights, storedOK, live, liveNights, liveOK)
	}
	if _, _, ok := db.briefingSRI(d(30)); ok {
		t.Fatal("a past date without a row must not be computed")
	}

	// Balance: the unsettled dates have snapshots, and the reader returns them
	// exactly as a fresh computation.
	if err := db.pool.QueryRow(ctx, `select count(*) from sleep_duration_balance_snapshot where wake_date between $1 and $2`, d(gridSettledDays), today).Scan(&snapshots); err != nil || snapshots != gridSettledDays+1 {
		t.Fatalf("balance snapshots = %d (%v), want %d", snapshots, err, gridSettledDays+1)
	}
	if err := db.pool.QueryRow(ctx, `select count(*) from sleep_duration_balance_snapshot where wake_date < $1`, d(gridSettledDays)).Scan(&snapshots); err != nil || snapshots != 0 {
		t.Fatalf("settled dates got snapshots: %d (%v)", snapshots, err)
	}
	for back := 0; back <= gridSettledDays; back++ {
		read, err := db.SleepDurationBalanceForDisplay(ctx, d(back), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		fresh, err := db.reconcileSleepDurationBalance(ctx, d(back), time.Now(), false)
		if err != nil {
			t.Fatal(err)
		}
		a, _ := json.Marshal(read)
		b, _ := json.Marshal(fresh)
		if string(a) != string(b) {
			t.Fatalf("%s balance read %s, fresh %s", d(back), a, b)
		}
	}
}

// A sleep goal changed with a past effective date reaches the saved balance
// snapshots older than the unsettled week: readers serve saved snapshots as
// they are, so the balance journal drain must recompute them.
func TestSleepGoalChangeRecomputesSettledBalances(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	d := func(back int) string { return gridDay(today, back) }
	old := d(20)
	if _, err := db.ReconcileSleepDurationBalance(ctx, old, time.Now()); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := db.pool.QueryRow(ctx, `select input_hash from sleep_duration_balance_snapshot where wake_date = $1`, old).Scan(&before); err != nil {
		t.Fatalf("no saved snapshot for %s: %v", old, err)
	}
	if err := db.SaveSleepGoal(ctx, health.SleepGoal{EffectiveDate: d(30), Hours: 9.5, Version: "manual-goal-v1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, err := db.PendingSleepBalanceDirtyDates(ctx); err != nil || n == 0 {
		t.Fatalf("goal change left no balance obligation: %d, %v", n, err)
	}
	if _, err := db.ReconcileDirtySleepBalances(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var after string
	if err := db.pool.QueryRow(ctx, `select input_hash from sleep_duration_balance_snapshot where wake_date = $1`, old).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Fatalf("the settled snapshot of %s kept the old goal", old)
	}
	read, err := db.SleepDurationBalanceForDisplay(ctx, old, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := db.reconcileSleepDurationBalance(ctx, old, time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(read)
	b, _ := json.Marshal(fresh)
	if string(a) != string(b) {
		t.Fatalf("%s balance read %s, fresh %s", old, a, b)
	}
	if n, err := db.PendingSleepBalanceDirtyDates(ctx); err != nil || n != 0 {
		t.Fatalf("obligations left after the drain: %d, %v", n, err)
	}
}

// A settled saved balance snapshot is recomputed when a grid rebuild covers
// its date (a grid rule change rebuilds the full range) and left alone by a
// pass that starts after it.
func TestGridRebuildRepairsSavedSettledBalances(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	d := func(back int) string { return gridDay(today, back) }
	old := d(20)
	if _, err := db.ReconcileSleepDurationBalance(ctx, old, time.Now()); err != nil {
		t.Fatal(err)
	}
	hash := func() string {
		t.Helper()
		var h string
		if err := db.pool.QueryRow(ctx, `select input_hash from sleep_duration_balance_snapshot where wake_date = $1`, old).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	good := hash()
	gridExec(t, db, `update sleep_duration_balance_snapshot set input_hash = 'inherited' where wake_date = $1`, old)
	if err := db.rebuildGridSleep(ctx, d(gridSettledDays), today); err != nil {
		t.Fatal(err)
	}
	if h := hash(); h != "inherited" {
		t.Fatalf("a pass after %s rewrote its snapshot: %s", old, h)
	}
	// A unit that ends before the snapshot leaves it to its own unit: a full
	// rebuild must not recompute every later snapshot once per unit.
	if err := db.rebuildGridSleep(ctx, d(30), d(21)); err != nil {
		t.Fatal(err)
	}
	if h := hash(); h != "inherited" {
		t.Fatalf("a unit ending before %s rewrote its snapshot: %s", old, h)
	}
	if err := db.rebuildGridSleep(ctx, d(30), today); err != nil {
		t.Fatal(err)
	}
	if h := hash(); h != good {
		t.Fatalf("the rebuild left %s at %s, want %s", old, h, good)
	}
}

// A tenant time zone change recomputes every saved balance snapshot: the
// windows run noon to noon in the tenant zone.
func TestTimezoneChangeRecomputesSavedBalances(t *testing.T) {
	db, cleanup, today := gridReadSetup(t)
	defer cleanup()
	ctx := context.Background()
	old := gridDay(today, 20)
	if _, err := db.ReconcileSleepDurationBalance(ctx, old, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveUserSettings(ctx, map[string]string{"report_lang": "en"}); err != nil {
		t.Fatal(err)
	}
	if n, err := db.PendingSleepBalanceDirtyDates(ctx); err != nil || n != 0 {
		t.Fatalf("a setting outside the zone left balance obligations: %d, %v", n, err)
	}
	if err := db.SaveUserSettings(ctx, map[string]string{"timezone": "America/New_York"}); err != nil {
		t.Fatal(err)
	}
	if n, err := db.PendingSleepBalanceDirtyDates(ctx); err != nil || n == 0 {
		t.Fatalf("a zone change left no balance obligation: %d, %v", n, err)
	}
	gridExec(t, db, `update sleep_duration_balance_snapshot set input_hash = 'old-zone' where wake_date = $1`, old)
	if _, err := db.ReconcileDirtySleepBalances(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var h string
	if err := db.pool.QueryRow(ctx, `select input_hash from sleep_duration_balance_snapshot where wake_date = $1`, old).Scan(&h); err != nil || h == "old-zone" {
		t.Fatalf("the drain left %s at %q (%v)", old, h, err)
	}
}
