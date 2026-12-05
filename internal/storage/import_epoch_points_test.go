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
	counters, err := session.Commit()
	if err != nil {
		t.Fatalf("commit import: %v", err)
	}
	if counters.ParsedPoints != 2 || counters.InsertedPoints != 1 || counters.SkippedPoints != 1 {
		t.Fatalf("counters parsed=%d inserted=%d skipped=%d, want 2/1/1", counters.ParsedPoints, counters.InsertedPoints, counters.SkippedPoints)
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

func TestImportAddPointsEpochOnlyBatchStillVerifiesLease(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	session := beginTestXMLImport(t, db, "epoch-import-lease")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := db.pool.Exec(ctx, `UPDATE import_runs SET lease_token = gen_random_uuid() WHERE id = $1`, session.runID); err != nil {
		t.Fatal(err)
	}
	err := session.AddPoints([]MetricPoint{
		{MetricName: "heart_rate", Units: "count/min", Date: "1970-01-01 00:00:00 +0000", Qty: 60, Source: "Apple Watch"},
	})
	if err == nil {
		t.Fatal("an epoch-only batch with a revoked lease must return the lease error")
	}
}

func TestMalformedSuffixTimestampIsNotJudgedByStorageFilter(t *testing.T) {
	if IsImplausibleMetricTime("1970-01-01junk") || IsImplausibleMetricTime("1970-01-01 00:00:00 junk") {
		t.Fatal("a malformed timestamp must not be treated as implausible")
	}
	if !IsImplausibleMetricTime("1970-01-01 00:00:00 +0000") || IsImplausibleMetricTime("2000-01-01 00:00:00 +0000") {
		t.Fatal("a well-formed pre-cutoff timestamp is implausible, the cutoff itself is not")
	}
	in := []MetricPoint{{MetricName: "heart_rate", Date: "1970-01-01junk"}}
	if got := dropImplausiblePoints(in, "test"); len(got) != 1 {
		t.Fatalf("malformed point dropped by the storage filter: %v", got)
	}
}
