package storage

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Item 2: no plausible source date lies inside the journal's range.
func TestCacheMaintenanceEmptyPlausibleRangeCompletesCursorKeepsDirty(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	// Walking 2000..2026 in every phase cannot finish within this deadline.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	valid := db.Today()

	if _, err := db.withCacheMaintenanceTx(ctx, func(_ pgx.Tx, state *CacheMaintenanceState) error {
		state.TargetIdentity = CacheMaintenanceIdentity()
		state.Phase = CacheMaintenancePhaseBaseline
		state.FromDate = "1970-01-01"
		state.NextDate = "1970-01-05"
		state.EndDate = "2026-01-01"
		state.Generation++
		state.Dirty[valid] = state.Generation
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settled, err := db.narrowClampedMaintenanceRange(ctx, loaded)
	if err != nil {
		t.Fatal(err)
	}
	if settled.Phase != CacheMaintenancePhaseComplete || settled.NextDate != "" || settled.TargetIdentity == "" {
		t.Fatalf("historical cursor not completed: %#v", settled)
	}
	if settled.Dirty[valid] == 0 {
		t.Fatalf("outstanding dirty work lost: %v", settled.Dirty)
	}

	var captured map[string]uint64
	finish := func([]string) error {
		var err error
		if captured, err = db.CaptureCacheDirty(ctx, nil); err != nil {
			return err
		}
		return db.CompleteCacheDirty(ctx, captured)
	}
	if err := db.RunCacheMaintenance(ctx, "UTC", finish); err != nil {
		t.Fatalf("run: %v", err)
	}
	if captured[valid] == 0 || len(captured) != 1 {
		t.Fatalf("finish captured %v, want only %s", captured, valid)
	}
	state, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.TargetIdentity != "" || state.CompletedIdentity != CacheMaintenanceIdentity() {
		t.Fatalf("run did not complete: %#v", state)
	}
	var rows int
	if err := db.pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM daily_scores) + (SELECT COUNT(*) FROM hourly_metrics)`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("cache rows written for an empty range: %d err=%v", rows, err)
	}
}

// Item 3: a pre-cutoff stored row is not an equivalent rendering.
func TestEquivalentDateResolutionIgnoresPreCutoffRows(t *testing.T) {
	const legacy = "1999-12-31 23:30:00 +0100"
	const incoming = "2000-01-01 00:30:00 +0200" // the same instant

	// Ingestion stores the canonical units, so the legacy row must carry them
	// for the two renderings to be the same observation.
	units := CanonicalMetricPoint(MetricPoint{MetricName: "heart_rate", Units: "count/min", Date: incoming, Qty: 61, Source: "Watch"}).Units
	seedLegacy := func(t *testing.T, db *DB, origin, content string) {
		t.Helper()
		var receipt int64
		if err := db.pool.QueryRow(context.Background(), `INSERT INTO health_records (content_type, payload) VALUES ($1, '{}') RETURNING id`, content).Scan(&receipt); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(context.Background(), `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, origin)
			VALUES ($1, 'heart_rate', $4, $2, 61, 'Watch', $3)`, receipt, legacy, origin, units); err != nil {
			t.Fatal(err)
		}
	}
	storedDates := func(t *testing.T, db *DB) []string {
		t.Helper()
		rows, err := db.pool.Query(context.Background(), `SELECT date FROM metric_points WHERE metric_name='heart_rate' ORDER BY date`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var d string
			if err := rows.Scan(&d); err != nil {
				t.Fatal(err)
			}
			out = append(out, d)
		}
		return out
	}

	t.Run("live", func(t *testing.T) {
		db, cleanup := testDB(t)
		defer cleanup()
		seedLegacy(t, db, "live", "application/json")
		id, err := db.InsertRaw(Record{ContentType: "application/json", Payload: "{}"})
		if err != nil {
			t.Fatal(err)
		}
		written, dates, err := db.insertPointsWithCacheDates(id, []MetricPoint{
			{MetricName: "heart_rate", Units: "count/min", Date: incoming, Qty: 61, Source: "Watch"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(written) != 1 || written[0].Date != incoming || len(dates) != 1 || dates[0] != "2000-01-01" {
			t.Fatalf("returned written=%v dates=%v, want the incoming rendering kept", written, dates)
		}
		stored := storedDates(t, db)
		if len(stored) != 2 || stored[0] != legacy || stored[1] != incoming {
			t.Fatalf("stored dates = %v", stored)
		}
	})

	t.Run("xml promotion", func(t *testing.T) {
		db, cleanup := testDB(t)
		defer cleanup()
		seedLegacy(t, db, "apple_health_xml", "apple-health-import")
		session := beginTestXMLImport(t, db, "epoch-equivalent-xml")
		if err := session.AddPoints([]MetricPoint{
			{MetricName: "heart_rate", Units: "count/min", Date: incoming, Qty: 61, Source: "Watch"},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Commit(); err != nil {
			t.Fatal(err)
		}
		stored := storedDates(t, db)
		if len(stored) != 2 || stored[0] != legacy || stored[1] != incoming {
			t.Fatalf("stored dates = %v", stored)
		}
	})
}

// Item 4: bounds are validated before the pre-cutoff clamp.
func TestReconcileSleepBalancesAfterValidatesBoundsBeforeClamp(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now()
	for _, from := range []string{"", "1999-02-30", "not-a-date"} {
		if err := db.ReconcileSleepDurationBalancesAfter(ctx, from, "2026-06-10", now); err == nil {
			t.Fatalf("from %q: expected a parse error", from)
		}
	}
	if err := db.ReconcileSleepDurationBalancesAfter(ctx, "1970-01-01", "bad", now); err == nil {
		t.Fatal("expected a parse error for the through date")
	}
	var snapshots int
	if err := db.pool.QueryRow(ctx, `SELECT COUNT(*) FROM sleep_duration_balance_snapshot`).Scan(&snapshots); err != nil || snapshots != 0 {
		t.Fatalf("snapshots written before validation: %d err=%v", snapshots, err)
	}
	// A valid pre-cutoff start is clamped, not an error.
	if err := db.ReconcileSleepDurationBalancesAfter(ctx, "1970-01-01", "2000-01-02", now); err != nil {
		t.Fatalf("clamped range: %v", err)
	}
}
