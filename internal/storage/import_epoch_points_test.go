package storage

import (
	"context"
	"testing"
	"time"
)

func TestImportAddPointsSkipsPointsBeforeCutoff(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	session := beginTestXMLImport(t, db, "epoch-import-cutoff")
	if err := session.AddPoints([]MetricPoint{
		{MetricName: "heart_rate", Units: "count/min", Date: "1970-01-01 00:00:00 +0000", Qty: 60, Source: "Apple Watch"},
		{MetricName: "heart_rate", Units: "count/min", Date: "2000-01-01 00:00:00 +0000", Qty: 61, Source: "Apple Watch"},
	}); err != nil {
		t.Fatalf("stage points: %v", err)
	}
	if _, err := session.Commit(); err != nil {
		t.Fatalf("commit import: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var total, epoch int
	if err := db.pool.QueryRow(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE date < '2000') FROM metric_points WHERE metric_name = 'heart_rate'`).Scan(&total, &epoch); err != nil {
		t.Fatal(err)
	}
	if total != 1 || epoch != 0 {
		t.Fatalf("stored total=%d epoch=%d, want only the boundary point", total, epoch)
	}
	state, err := db.LoadCacheMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Dirty) != 1 || state.Dirty["2000-01-01"] == 0 {
		t.Fatalf("dirty dates = %v, want only 2000-01-01", state.Dirty)
	}
}
