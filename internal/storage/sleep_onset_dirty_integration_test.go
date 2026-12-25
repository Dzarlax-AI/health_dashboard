package storage

import (
	"context"
	"reflect"
	"testing"
)

// A sleep dated D+1 sets the onset of D, so every path that adds, corrects or
// removes it marks D too: the day-stress rebuild starts at the oldest dirty date.
func TestSleepMarksTheDayItEnds(t *testing.T) {
	const day, next = "2026-11-20", "2026-11-21"
	both := []string{day, next}
	stage := func(at string, hours float64) MetricPoint {
		return MetricPoint{MetricName: "sleep_core", Units: "hr", Source: "Apple Watch", Date: at + " +0000", Qty: hours}
	}
	late := stage(next+" 03:00:00", 6)
	open := func(t *testing.T) *DB {
		db, cleanup := testDB(t)
		t.Cleanup(cleanup)
		if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
			t.Fatal(err)
		}
		return db
	}
	check := func(t *testing.T, db *DB, what string, want []string, change func()) {
		t.Helper()
		g := gsGeneration(t, db)
		change()
		if got := gsDirtyAfter(t, db, g); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: dirty %v, want %v", what, got, want)
		}
	}
	insert := func(t *testing.T, db *DB, p MetricPoint) func() {
		return func() { insertHRVRepairPoints(t, db, []MetricPoint{p}) }
	}

	t.Run("live", func(t *testing.T) {
		db := open(t)
		check(t, db, "added", both, insert(t, db, late))
		check(t, db, "corrected", both, insert(t, db, stage(next+" 03:00:00", 5)))
		check(t, db, "removed", both, insert(t, db, stage(next+" 03:00:00", 0)))
		check(t, db, "the end of a long late night", both, insert(t, db, stage(next+" 13:00:00", 0.5)))
		check(t, db, "the evening belongs to the next night", []string{next}, insert(t, db, stage(next+" 23:00:00", 1)))
		total := stage(next+" 00:00:00", 6)
		total.MetricName = "sleep_total"
		check(t, db, "a daily total is no segment", []string{next}, insert(t, db, total))
	})
	t.Run("with a night total", func(t *testing.T) {
		db := open(t)
		check(t, db, "added", both, func() {
			var id int64
			if err := db.pool.QueryRow(context.Background(), `INSERT INTO health_records(payload) VALUES('{}') RETURNING id`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			night := MetricPoint{MetricName: "night_sleep_total", Units: "hr", Source: "Apple Watch", Date: next + " 09:00:00 +0000", Qty: 6}
			if _, _, err := db.InsertAcceptedPointsWithDates(id, []MetricPoint{late, night}, nil); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("bulk", func(t *testing.T) {
		db := open(t)
		check(t, db, "added", both, func() {
			if _, err := db.BulkInsertPoints("late night", []MetricPoint{late}); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("archive import", func(t *testing.T) {
		db := open(t)
		check(t, db, "added", both, func() {
			session := beginTestXMLImport(t, db, "late-night")
			if err := session.AddPoints([]MetricPoint{late}); err != nil {
				t.Fatal(err)
			}
			if _, err := session.Commit(); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("auto export removed", func(t *testing.T) {
		db := open(t)
		insert(t, db, late)()
		if _, err := db.pool.Exec(context.Background(), `UPDATE health_records SET automation_name='Health dash - Hourly'`); err != nil {
			t.Fatal(err)
		}
		check(t, db, "removed", both, func() { db.RemoveAutoExportForRange(next, next) })
	})
	t.Run("impossible value", func(t *testing.T) {
		db := open(t)
		insert(t, db, late)()
		if _, err := db.pool.Exec(context.Background(), `UPDATE metric_points SET qty=30 WHERE metric_name='sleep_core'`); err != nil {
			t.Fatal(err)
		}
		check(t, db, "flagged", both, func() {
			if n, err := db.MarkExistingImpossible(); err != nil || n != 1 {
				t.Fatalf("flagged %d, %v", n, err)
			}
		})
	})
}
