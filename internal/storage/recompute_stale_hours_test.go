package storage

import (
	"context"
	"errors"
	"fmt"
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

// Codex round 1, findings 2 and 3: a catch-up date must end exactly as the
// Today coordinator's live cache stage would leave it. The oracle reruns the
// live writer and the per-date baseline/sustained chain on the same dates
// afterwards: nothing may change, and a heart-rate-only night keeps its
// overnight baseline.
func TestCatchUpMatchesLiveCacheStage(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	savedMin := maintenanceCatchUpMinDates
	maintenanceCatchUpMinDates = 1
	defer func() { maintenanceCatchUpMinDates = savedMin }()

	today, err := time.Parse(isoDate, db.Today())
	if err != nil {
		t.Fatal(err)
	}
	from := today.AddDate(0, 0, -40).Format(isoDate)
	archiveDay := today.AddDate(0, 0, -10).Format(isoDate)
	sleepDay := today.AddDate(0, 0, -9).Format(isoDate)
	hrDay := today.AddDate(0, 0, -8).Format(isoDate)
	rec, err := db.InsertRaw(Record{AutomationName: "catch-up-live", ContentType: "application/json; metrics-contract=2", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	insert := func(metric, unit, date, source string, qty float64) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source) VALUES ($1,$2,$3,$4,$5,$6)`,
			rec, metric, unit, date, qty, source); err != nil {
			t.Fatal(err)
		}
	}
	insert("active_energy", "kcal", from+" 10:05:00 +0000", "Apple Watch", 1)
	insert("__healthkit_archive_sample:step_count", "count", archiveDay+" 10:05:00 +0000", "Apple Watch", 700)
	insert("__healthkit_archive_sample:step_count", "count", archiveDay+" 11:05:00 +0000", "Apple Watch", 300)
	insert("sleep_custom_phase", "hr", sleepDay+" 01:10:00 +0000", "Apple Watch", 0.5)
	insert("sleep_custom_phase", "hr", sleepDay+" 01:40:00 +0000", "Apple Watch", 0.25)
	for m := 0; m < 180; m += 5 {
		insert("heart_rate", "count/min", fmt.Sprintf("%s %02d:%02d:00 +0000", hrDay, 3+m/60, m%60), "Apple Watch", float64(50+m%7))
	}
	dirty := []string{archiveDay, sleepDay, hrDay}
	if err := db.MarkCacheDirty(ctx, dirty); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BeginCacheMaintenance(ctx, from, db.Today()); err != nil {
		t.Fatal(err)
	}
	finish := func([]string) error {
		captured, err := db.CaptureCacheDirty(ctx, nil)
		if err != nil {
			return err
		}
		if len(captured) != 0 {
			t.Errorf("finish inherited %v; catch-up should have absorbed every date", captured)
		}
		return db.CompleteCacheDirty(ctx, captured)
	}
	if err := db.RunCacheMaintenance(ctx, "UTC", finish); err != nil {
		t.Fatalf("run: %v", err)
	}
	snapshot := func() string {
		t.Helper()
		var out string
		if err := db.pool.QueryRow(ctx, `SELECT coalesce(string_agg(r, '|' ORDER BY r), '') FROM (
			SELECT concat_ws(',', metric_name, hour, source, round(avg_val::numeric,6), round(min_val::numeric,6), round(max_val::numeric,6), sample_count) r
			  FROM hourly_metrics WHERE SUBSTRING(hour,1,10) = ANY($1)
			UNION ALL
			SELECT concat_ws(',', date, steps, calories, sleep_total, sleep_core, round(baseline_hr_overnight::numeric,6), sustained_hr_load) FROM daily_scores WHERE date = ANY($1)) x`, dirty).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	after := snapshot()
	var baseline *float64
	if err := db.pool.QueryRow(ctx, `SELECT baseline_hr_overnight FROM daily_scores WHERE date=$1`, hrDay).Scan(&baseline); err != nil {
		t.Fatalf("heart-rate-only day has no daily row after catch-up: %v", err)
	}
	if baseline == nil {
		t.Fatal("heart-rate-only day lost its overnight baseline")
	}
	if err := db.UpsertRecentCache(dirty, false); err != nil {
		t.Fatal(err)
	}
	if live := snapshot(); live != after {
		t.Fatalf("catch-up differs from the live cache stage:\ncatch-up: %s\nlive:     %s", after, live)
	}
}

// Codex round 1, finding 1 (pre-existing on main): invalidating a range after
// an import of unrelated metrics must not erase a legacy step hour that is the
// last record of its steps, nor the daily steps it carries, and the recompute
// keeps both.
func TestInvalidateDateRangeKeepsLegacyStepHours(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const day = "2024-05-14"
	rec := insertTestRawRecord(t, db, "invalidate-steps")
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source) VALUES ($1,'active_energy','kcal',$2,40,'Apple Watch')`, rec, day+" 10:05:00 +0200"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO hourly_metrics (metric_name, hour, source, avg_val, min_val, max_val, sample_count) VALUES ('step_count', $1, 'Apple Watch', 1234, 1234, 1234, 1)`, day+" 09:00"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, steps, calories) VALUES ($1, 1234, 40)`, day); err != nil {
		t.Fatal(err)
	}
	read := func(stage string) {
		t.Helper()
		var hours int
		var steps *float64
		if err := db.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM hourly_metrics WHERE metric_name='step_count' AND SUBSTRING(hour,1,10)=$1),
			(SELECT steps FROM daily_scores WHERE date=$1)`, day).Scan(&hours, &steps); err != nil {
			t.Fatal(err)
		}
		if hours != 1 || steps == nil || *steps != 1234 {
			t.Fatalf("%s: step hours=%d steps=%v, want the legacy hour and 1234", stage, hours, steps)
		}
	}
	db.InvalidateDateRangeAggregates(day, day)
	read("after invalidation")
	var activeHours int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM hourly_metrics WHERE metric_name='active_energy'`).Scan(&activeHours); err != nil {
		t.Fatal(err)
	}
	if activeHours != 0 {
		t.Fatalf("non-step hours were not invalidated: %d", activeHours)
	}
	if err := db.runCacheTransaction(ctx, func(unit *DB) error {
		return unit.rebuildHistoricalAggregateRange(ctx, day, day, nil)
	}); err != nil {
		t.Fatal(err)
	}
	read("after recompute")
}

// Codex round 1, finding 4: once a scored day loses its last HRV, resting HR
// and sleep inputs, the derived phase clears its old score in both writer
// shapes. A row that never had a score is left alone.
func TestDerivedPhaseClearsWithdrawnReadiness(t *testing.T) {
	for _, rangeWriter := range []bool{true, false} {
		name := "per-date"
		if rangeWriter {
			name = "range"
		}
		t.Run(name, func(t *testing.T) {
			saved := maintenanceDerivedRange
			maintenanceDerivedRange = rangeWriter
			defer func() { maintenanceDerivedRange = saved }()
			db, cleanup := testDB(t)
			defer cleanup()
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			const day, quiet = "2024-05-14", "2024-05-13"
			if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, readiness, score_version, energy_capacity) VALUES ($1, 70, 4, 77), ($2, NULL, 4, NULL)`, day, quiet); err != nil {
				t.Fatal(err)
			}
			if err := db.rebuildMaintenanceDependenciesRange(ctx, quiet, day, "UTC"); err != nil {
				t.Fatal(err)
			}
			var readiness, version, capacity *int
			if err := db.pool.QueryRow(ctx, `SELECT readiness, score_version, energy_capacity FROM daily_scores WHERE date=$1`, day).Scan(&readiness, &version, &capacity); err != nil {
				t.Fatal(err)
			}
			if readiness != nil || version != nil {
				t.Fatalf("withdrawn score survived: readiness=%v version=%v", readiness, version)
			}
			if capacity == nil || *capacity != 77 {
				t.Fatalf("energy snapshot changed: %v", capacity)
			}
			if err := db.pool.QueryRow(ctx, `SELECT score_version FROM daily_scores WHERE date=$1`, quiet).Scan(&version); err != nil {
				t.Fatal(err)
			}
			if version == nil || *version != 4 {
				t.Fatalf("unscored row was rewritten: score_version=%v", version)
			}
		})
	}
}

// catchUpFixture prepares a full recompute whose dirty dates are all taken by
// the catch-up (threshold 1, one date per unit).
func catchUpFixture(t *testing.T) (db *DB, ctx context.Context, rec int64, today time.Time, insert func(metric, unit, date string, qty float64), done func()) {
	t.Helper()
	db, cleanup := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	savedMin, savedChunk := maintenanceCatchUpMinDates, maintenanceCatchUpChunkDates
	maintenanceCatchUpMinDates, maintenanceCatchUpChunkDates = 1, 1
	var err error
	today, err = time.Parse(isoDate, db.Today())
	if err != nil {
		t.Fatal(err)
	}
	rec, err = db.InsertRaw(Record{AutomationName: "catch-up", ContentType: "application/json; metrics-contract=2", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	insert = func(metric, unit, date string, qty float64) {
		t.Helper()
		if _, err := db.pool.Exec(context.Background(), `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source) VALUES ($1,$2,$3,$4,$5,'Apple Watch')`,
			rec, metric, unit, date, qty); err != nil {
			t.Fatal(err)
		}
	}
	insert("active_energy", "kcal", today.AddDate(0, 0, -40).Format(isoDate)+" 10:05:00 +0000", 1)
	return db, ctx, rec, today, insert, func() {
		maintenanceCatchUpMinDates, maintenanceCatchUpChunkDates = savedMin, savedChunk
		catchUpAfterChunkHook = nil
		cancel()
		cleanup()
	}
}

func runCatchUpRecompute(t *testing.T, db *DB, ctx context.Context, today time.Time) map[string]uint64 {
	t.Helper()
	if _, err := db.BeginCacheMaintenance(ctx, today.AddDate(0, 0, -40).Format(isoDate), db.Today()); err != nil {
		t.Fatal(err)
	}
	var atFinish map[string]uint64
	finish := func([]string) error {
		// Stands in for the coordinator: what it inherits is reported.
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
	return atFinish
}

// Codex round 2, finding 1: a catch-up date whose last point in an hour was
// deleted must not keep that hour, or its share of the daily value.
func TestCatchUpDropsHoursWithoutPoints(t *testing.T) {
	db, ctx, _, today, insert, done := catchUpFixture(t)
	defer done()
	day := today.AddDate(0, 0, -10).Format(isoDate)
	insert("active_energy", "kcal", day+" 10:05:00 +0000", 40)
	insert("active_energy", "kcal", day+" 11:05:00 +0000", 60)
	if err := db.UpsertRecentCache([]string{day}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM metric_points WHERE metric_name='active_energy' AND date=$1`, day+" 11:05:00 +0000"); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkCacheDirty(ctx, []string{day}); err != nil {
		t.Fatal(err)
	}
	if atFinish := runCatchUpRecompute(t, db, ctx, today); len(atFinish) != 0 {
		t.Fatalf("catch-up left %v dirty", atFinish)
	}
	var hours int
	var calories *float64
	if err := db.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM hourly_metrics WHERE metric_name='active_energy' AND SUBSTRING(hour,1,10)=$1),
		(SELECT calories FROM daily_scores WHERE date=$1)`, day).Scan(&hours, &calories); err != nil {
		t.Fatal(err)
	}
	if hours != 1 || calories == nil || *calories != 40 {
		t.Fatalf("hours=%d calories=%v, want the one surviving hour and 40", hours, calories)
	}
}

// Codex round 2, finding 2: dates mutated between catch-up units, one already
// rebuilt and one still queued, end either rebuilt with the new point or still
// dirty, never clean with stale values.
func TestCatchUpMutationBetweenUnits(t *testing.T) {
	db, ctx, _, today, insert, done := catchUpFixture(t)
	defer done()
	early := today.AddDate(0, 0, -11).Format(isoDate)
	late := today.AddDate(0, 0, -10).Format(isoDate)
	insert("active_energy", "kcal", early+" 10:05:00 +0000", 40)
	insert("active_energy", "kcal", late+" 10:05:00 +0000", 40)
	if err := db.MarkCacheDirty(ctx, []string{early, late}); err != nil {
		t.Fatal(err)
	}
	catchUpAfterChunkHook = func(done int) {
		if done != 1 {
			return
		}
		for _, d := range []string{early, late} {
			insert("active_energy", "kcal", d+" 12:05:00 +0000", 5)
		}
		if err := db.MarkCacheDirty(context.Background(), []string{early, late}); err != nil {
			t.Errorf("mutate: %v", err)
		}
	}
	atFinish := runCatchUpRecompute(t, db, ctx, today)
	for _, d := range []string{early, late} {
		var calories *float64
		if err := db.pool.QueryRow(ctx, `SELECT calories FROM daily_scores WHERE date=$1`, d).Scan(&calories); err != nil {
			t.Fatal(err)
		}
		if atFinish[d] == 0 && (calories == nil || *calories != 45) {
			t.Fatalf("%s is clean with calories=%v, want 45 or still dirty (finish=%v)", d, calories, atFinish)
		}
	}
}

// Codex round 2, finding 3: an input committed after the derived writer read
// its inputs, together with a fresh score, must not be erased by the clear.
func TestClearWithdrawnReadinessKeepsConcurrentScore(t *testing.T) {
	for _, rangeWriter := range []bool{true, false} {
		name := "per-date"
		if rangeWriter {
			name = "range"
		}
		t.Run(name, func(t *testing.T) {
			saved := maintenanceDerivedRange
			maintenanceDerivedRange = rangeWriter
			defer func() { maintenanceDerivedRange = saved; clearWithdrawnReadinessHook = nil }()
			db, cleanup := testDB(t)
			defer cleanup()
			ctx := context.Background()
			const day = "2024-05-14"
			rec := insertTestRawRecord(t, db, "concurrent-score")
			if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date) VALUES ($1)`, day); err != nil {
				t.Fatal(err)
			}
			clearWithdrawnReadinessHook = func() {
				if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source) VALUES ($1,'sleep_total','hr',$2,7.2,'Apple Watch')`, rec, day+" 07:00:00 +0000"); err != nil {
					t.Error(err)
				}
				if _, err := db.pool.Exec(ctx, `UPDATE daily_scores SET readiness=80, score_version=$2 WHERE date=$1`, day, ScoreVersion); err != nil {
					t.Error(err)
				}
			}
			if err := db.rebuildMaintenanceDependenciesRange(ctx, day, day, "UTC"); err != nil {
				t.Fatal(err)
			}
			var readiness *int
			if err := db.pool.QueryRow(ctx, `SELECT readiness FROM daily_scores WHERE date=$1`, day).Scan(&readiness); err != nil {
				t.Fatal(err)
			}
			if readiness == nil || *readiness != 80 {
				t.Fatalf("concurrent score erased: %v", readiness)
			}
		})
	}
}

// Formula 5 does not score from day HRV or resting HR, so a current-formula
// score on a date with only those (its night was withdrawn) is cleared.
func TestClearWithdrawnReadinessDropsScoreWithoutNight(t *testing.T) {
	if readinessNightWindowDisabled {
		t.Skip("formula 4")
	}
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const day = "2024-05-15"
	rec := insertTestRawRecord(t, db, "day-only")
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source) VALUES ($1,'heart_rate_variability','ms',$2,55,'Apple Watch')`, rec, day+" 07:00:00 +0000"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, readiness, score_version) VALUES ($1, 70, $2)`, day, ScoreVersion); err != nil {
		t.Fatal(err)
	}
	if err := db.clearWithdrawnReadiness(ctx, []string{day}); err != nil {
		t.Fatal(err)
	}
	var readiness *int
	if err := db.pool.QueryRow(ctx, `SELECT readiness FROM daily_scores WHERE date=$1`, day).Scan(&readiness); err != nil {
		t.Fatal(err)
	}
	if readiness != nil {
		t.Fatalf("score kept without a night: %v", *readiness)
	}
}
