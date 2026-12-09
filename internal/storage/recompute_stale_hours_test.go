package storage

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// F1: a full recompute after a delete must not keep hours, or the daily values
// they fed, whose points are gone. Both aggregate unit shapes are checked.
func TestHistoricalRebuildDropsHoursAndDailyValuesWithoutPoints(t *testing.T) {
	for _, rangeUnit := range []bool{true, false} {
		name := "per-date"
		if rangeUnit {
			name = "range"
		}
		t.Run(name, func(t *testing.T) {
			saved := maintenanceAggregatesRange
			maintenanceAggregatesRange = rangeUnit
			defer func() { maintenanceAggregatesRange = saved }()
			db, cleanup := testDB(t)
			defer cleanup()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()

			const day = "2024-05-14"
			rec := insertTestRawRecord(t, db, "stale-hours")
			seed := []struct {
				metric, unit, date, source string
				qty                        float64
			}{
				{"active_energy", "kcal", day + " 10:05:00 +0200", "Apple Watch", 40},
				{"active_energy", "kcal", day + " 11:05:00 +0200", "Apple Watch", 60},
				{"active_energy", "kcal", day + " 11:05:00 +0200", "Third Party", 500},
				{"resting_heart_rate", "count/min", day + " 08:00:00 +0200", "Apple Watch", 52},
				{"walking_double_support", "%", day + " 09:00:00 +0200", "Apple Watch", 30},
				{"sleep_core", "hr", day + " 01:00:00 +0200", "Apple Watch", 3},
				{"sleep_total", "hr", day + " 01:00:00 +0200", "Apple Watch", 3},
				{"step_count", "count", day + " 10:05:00 +0200", "Apple Watch", 500},
			}
			for _, p := range seed {
				if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source) VALUES ($1,$2,$3,$4,$5,$6)`,
					rec, p.metric, p.unit, p.date, p.qty, p.source); err != nil {
					t.Fatal(err)
				}
			}
			rebuild := func() {
				t.Helper()
				if err := db.runCacheTransaction(ctx, func(unit *DB) error {
					if rangeUnit {
						return unit.rebuildHistoricalAggregateRange(ctx, day, day, nil)
					}
					return unit.rebuildHistoricalAggregateDate(ctx, day)
				}); err != nil {
					t.Fatalf("rebuild: %v", err)
				}
			}
			hours := func(metric string) int {
				t.Helper()
				var n int
				if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM hourly_metrics WHERE metric_name=$1 AND SUBSTRING(hour,1,10)=$2`, metric, day).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			type daily struct {
				calories, rhr, sleepCore, steps *float64
				energy                          *int
			}
			read := func() daily {
				t.Helper()
				var d daily
				if err := db.pool.QueryRow(ctx, `SELECT calories, rhr_avg, sleep_core, steps, energy_capacity FROM daily_scores WHERE date=$1`, day).
					Scan(&d.calories, &d.rhr, &d.sleepCore, &d.steps, &d.energy); err != nil {
					t.Fatalf("daily row: %v", err)
				}
				return d
			}

			rebuild()
			if _, err := db.pool.Exec(ctx, `UPDATE daily_scores SET energy_capacity=77, energy_eod_current=40, energy_drain=37, energy_verdict='moderate' WHERE date=$1`, day); err != nil {
				t.Fatal(err)
			}
			before := read()
			if before.calories == nil || before.rhr == nil || before.sleepCore == nil || before.steps == nil {
				t.Fatalf("fixture did not produce daily values: %+v", before)
			}
			if hours("active_energy") != 3 || hours("walking_double_support") != 1 {
				t.Fatalf("fixture hours: active_energy=%d legacy=%d", hours("active_energy"), hours("walking_double_support"))
			}

			// Drop one source's hour, the whole resting HR, the legacy metric,
			// the night and the steps.
			if _, err := db.pool.Exec(ctx, `DELETE FROM metric_points WHERE (metric_name='active_energy' AND source='Third Party')
				OR metric_name IN ('resting_heart_rate','walking_double_support','sleep_core','sleep_total','step_count')`); err != nil {
				t.Fatal(err)
			}
			rebuild()

			if got := hours("active_energy"); got != 2 {
				t.Fatalf("active_energy hours = %d, want the 2 surviving Watch hours", got)
			}
			for _, metric := range []string{"resting_heart_rate", "walking_double_support", "sleep_core", "sleep_total"} {
				if got := hours(metric); got != 0 {
					t.Fatalf("%s kept %d hours without points", metric, got)
				}
			}
			// Legacy step hours stay by design (last record of their measurements).
			if got := hours("step_count"); got != 1 {
				t.Fatalf("step_count hours = %d, want the retained legacy hour", got)
			}
			after := read()
			if after.rhr != nil || after.sleepCore != nil {
				t.Fatalf("daily values without points survived: rhr=%v sleep_core=%v", after.rhr, after.sleepCore)
			}
			if after.calories == nil || *after.calories != 100 {
				t.Fatalf("calories = %v, want 100 from the Watch hours", after.calories)
			}
			if after.steps == nil {
				t.Fatal("steps from the retained legacy hour were cleared")
			}
			if after.energy == nil || *after.energy != 77 {
				t.Fatalf("energy column changed: %v", after.energy)
			}
		})
	}
}

// F2: invalidating a range clears the recomputable daily columns but keeps
// the rows, so the observed legacy Energy snapshots survive.
func TestInvalidateDateRangeKeepsEnergySnapshots(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const day = "2024-05-14"
	rec := insertTestRawRecord(t, db, "invalidate")
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source) VALUES ($1,'active_energy','kcal',$2,40,'Apple Watch')`, rec, day+" 10:05:00 +0200"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, calories, readiness, score_version, energy_capacity, energy_eod_current, energy_drain, energy_verdict)
		VALUES ($1, 40, 70, 4, 77, 40, 37, 'moderate')`, day); err != nil {
		t.Fatal(err)
	}
	db.InvalidateDateRangeAggregates(day, day)
	var calories *float64
	var readiness, capacity, eod, drain *int
	var verdict *string
	if err := db.pool.QueryRow(ctx, `SELECT calories, readiness, energy_capacity, energy_eod_current, energy_drain, energy_verdict FROM daily_scores WHERE date=$1`, day).
		Scan(&calories, &readiness, &capacity, &eod, &drain, &verdict); err != nil {
		t.Fatalf("daily row was deleted: %v", err)
	}
	if calories != nil || readiness != nil {
		t.Fatalf("recomputable columns kept: calories=%v readiness=%v", calories, readiness)
	}
	if capacity == nil || *capacity != 77 || eod == nil || *eod != 40 || drain == nil || *drain != 37 || verdict == nil || *verdict != "moderate" {
		t.Fatalf("energy snapshot lost: %v %v %v %v", capacity, eod, drain, verdict)
	}
	state, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.Dirty[day] == 0 {
		t.Fatal("invalidated date is not dirty")
	}
}

// F5: a large dirty journal joins the full recompute's aggregate phase and is
// absorbed there, so the finish callback no longer inherits it. A date mutated
// again during the run keeps its newer generation.
func TestFullRecomputeAbsorbsLargeDirtyJournal(t *testing.T) {
	for _, catchUp := range []bool{true, false} {
		name := "below-threshold"
		if catchUp {
			name = "catch-up"
		}
		t.Run(name, func(t *testing.T) {
			db, cleanup := testDB(t)
			defer cleanup()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			savedMin := maintenanceCatchUpMinDates
			maintenanceCatchUpMinDates = 3
			if !catchUp {
				maintenanceCatchUpMinDates = 1000
			}
			defer func() { maintenanceCatchUpMinDates = savedMin }()

			today, err := time.Parse(isoDate, db.Today())
			if err != nil {
				t.Fatal(err)
			}
			from := today.AddDate(0, 0, -30).Format(isoDate)
			rec := insertTestRawRecord(t, db, "catch-up")
			var dirty []string
			for i := 20; i <= 25; i++ {
				d := today.AddDate(0, 0, -30+i).Format(isoDate)
				dirty = append(dirty, d)
				if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source) VALUES ($1,'active_energy','kcal',$2,$3,'Apple Watch')`,
					rec, d+" 10:05:00 +0000", float64(i)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source) VALUES ($1,'active_energy','kcal',$2,1,'Apple Watch')`,
				rec, from+" 10:05:00 +0000"); err != nil {
				t.Fatal(err)
			}
			if err := db.MarkCacheDirty(ctx, dirty); err != nil {
				t.Fatal(err)
			}
			if _, err := db.BeginCacheMaintenance(ctx, from, db.Today()); err != nil {
				t.Fatal(err)
			}
			// One catch-up date is mutated again once the main aggregate loop runs.
			remutated := dirty[2]
			var once sync.Once
			savedHook := maintenanceAggregateBeforeLock
			maintenanceAggregateBeforeLock = func(string, string) {
				once.Do(func() {
					if err := db.MarkCacheDirty(context.Background(), []string{remutated}); err != nil {
						t.Errorf("remutate: %v", err)
					}
				})
			}
			defer func() { maintenanceAggregateBeforeLock = savedHook }()

			var atFinish map[string]uint64
			finish := func([]string) error {
				captured, err := db.CaptureCacheDirty(ctx, nil)
				if err != nil {
					return err
				}
				atFinish = captured
				return db.CompleteCacheDirty(ctx, captured)
			}
			if err := db.RunCacheMaintenance(ctx, "UTC", finish); err != nil {
				t.Fatalf("run: %v", err)
			}
			if catchUp {
				if len(atFinish) != 1 || atFinish[remutated] == 0 {
					t.Fatalf("finish inherited %v, want only the re-mutated %s", atFinish, remutated)
				}
			} else if len(atFinish) != len(dirty) {
				t.Fatalf("below the threshold finish inherited %d dates, want all %d", len(atFinish), len(dirty))
			}
			if catchUp {
				var n int
				if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM daily_scores WHERE date = ANY($1) AND calories IS NOT NULL`, dirty).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if n != len(dirty) {
					t.Fatalf("catch-up wrote %d daily calorie values, want %d", n, len(dirty))
				}
			}
			state, err := db.LoadCacheMaintenance(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if state.TargetIdentity != "" || state.CompletedIdentity != CacheMaintenanceIdentity() || len(state.Dirty) != 0 {
				t.Fatalf("run did not complete cleanly: %#v", state)
			}
		})
	}
}

// F5: the startup wait keeps waiting through a long healthy pass and returns
// at once when the pass fails.
func TestWaitForIdleWhileHealthy(t *testing.T) {
	c := testTodayCoordinator()
	c.failureCooldown = time.Hour
	db := &DB{}
	release := make(chan struct{})
	derive := func([]string) error { <-release; return nil }
	c.TriggerRefresh(context.Background(), db, "health", TodayDerivedRefresh{Dates: []string{"2026-09-30"}, CacheReady: true}, nil, derive, todayTimezone, nil)
	done := make(chan error, 1)
	go func() { done <- c.WaitForIdleWhileHealthy(context.Background(), db) }()
	select {
	case err := <-done:
		t.Fatalf("returned during a healthy pass: %v", err)
	case <-time.After(60 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("healthy pass: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("did not return after the pass")
	}

	failing := func([]string) error { return errors.New("transient") }
	c.TriggerRefresh(context.Background(), db, "health", TodayDerivedRefresh{Dates: []string{"2026-10-01"}, CacheReady: true}, nil, failing, todayTimezone, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := c.WaitForIdleWhileHealthy(ctx, db); !errors.Is(err, ErrTodayDerivedStateFailing) {
		t.Fatalf("failing pass: %v, want ErrTodayDerivedStateFailing", err)
	}
}
