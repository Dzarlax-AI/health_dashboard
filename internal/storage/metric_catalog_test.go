package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"health-receiver/internal/testdb"
)

func TestMetricCatalogSnapshotLifecycle(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	if _, err := db.ReadMetricCatalog(ctx, false); !errors.Is(err, ErrMetricCatalogUnavailable) {
		t.Fatalf("unprepared catalog: %v", err)
	}
	if err := db.SeedEmptyMetricCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, err := db.ReadMetricCatalog(ctx, true); err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("valid empty catalog: %v", err)
	}

	raw, err := db.InsertRaw(Record{ContentType: "application/json; metrics-contract=2", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	addDay := func(day string) {
		t.Helper()
		if err := db.InsertPoints(raw, []MetricPoint{
			{MetricName: "six_minute_walking_test_distance", Units: "m", Date: day + " 12:00:00 +0000", Source: "Fixture", Qty: 500},
			{MetricName: "sleep_total", Units: "hr", Date: day + " 00:00:00 +0000", Source: "Fixture", Qty: 8},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.rebuildRecentAggregateDate(ctx, day, liveDailySQL(false)); err != nil {
			t.Fatal(err)
		}
	}
	addDay("2026-07-01")
	if err := db.PrepareMetricCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []bool{false, true} {
		want, err := db.ListMetricsForContract(legacy)
		if err != nil {
			t.Fatal(err)
		}
		got, err := db.ReadMetricCatalog(ctx, legacy)
		if err != nil || !slices.Equal(got, want) || len(got) < 2 {
			t.Fatalf("catalog parity legacy=%t: %v", legacy, err)
		}
	}

	var schema string
	if err := db.pool.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	readerPool, err := testdb.NewPool(ctx, testdb.DSN(t), schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(readerPool.Close)
	reader := &DB{pool: readerPool}
	initial, err := reader.readMetricCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checkSnapshot := func(expected metricCatalogSnapshot) {
		t.Helper()
		current, err := reader.readMetricCatalog(ctx)
		if err != nil || current.Generation != expected.Generation ||
			!current.BuiltAt.Equal(expected.BuiltAt) || !slices.Equal(current.Metrics, expected.Metrics) {
			t.Fatalf("catalog changed before publication: %v", err)
		}
	}

	// The write happens after the builder has observed its generation and
	// after its first catalog query. Both tables must still reflect day 1.
	gated := &catalogTestPool{storagePool: db.pool, queried: make(chan struct{}), resume: make(chan struct{})}
	builder := &DB{pool: gated}
	buildCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	reconcileAfter := time.Now()
	buildDone := make(chan error, 1)
	go func() {
		_, err := builder.RefreshMetricCatalog(buildCtx, reconcileAfter, 0)
		buildDone <- err
	}()
	select {
	case <-gated.queried:
	case err := <-buildDone:
		t.Fatalf("builder exited before reading catalog inputs: %v", err)
	case <-buildCtx.Done():
		t.Fatal(buildCtx.Err())
	}
	addDay("2026-07-02")
	checkSnapshot(initial)
	if _, err := reader.RefreshMetricCatalog(ctx, reconcileAfter, 0); !errors.Is(err, ErrMetricCatalogBusy) {
		t.Fatalf("competing builder took installation lock: %v", err)
	}
	close(gated.resume)
	if err := <-buildDone; err != nil {
		t.Fatal(err)
	}
	inFlight, err := reader.readMetricCatalog(ctx)
	if err != nil || inFlight.Generation != initial.Generation || !slices.Equal(inFlight.Metrics, initial.Metrics) {
		t.Fatalf("in-flight publication mixed source generations: %v", err)
	}
	if built, err := reader.RefreshMetricCatalog(ctx, reconcileAfter, time.Hour); err != nil || built {
		t.Fatalf("generation bypassed coalescing: built=%t %v", built, err)
	}

	// Make the exact builder fail while settings remain available.
	if _, err := db.pool.Exec(ctx, `ALTER TABLE hourly_metrics RENAME TO catalog_unavailable_hours`); err != nil {
		t.Fatal(err)
	}
	_, buildErr := reader.RefreshMetricCatalog(ctx, reconcileAfter, 0)
	if _, err := db.pool.Exec(ctx, `ALTER TABLE catalog_unavailable_hours RENAME TO hourly_metrics`); err != nil {
		t.Fatal(err)
	}
	if buildErr == nil {
		t.Fatal("builder accepted missing input")
	}
	checkSnapshot(inFlight)
	if built, err := reader.RefreshMetricCatalog(ctx, reconcileAfter, 0); err != nil || !built {
		t.Fatalf("new generation was lost: built=%t %v", built, err)
	}
	current, err := reader.readMetricCatalog(ctx)
	if err != nil || current.Generation == initial.Generation || len(current.Metrics) != len(initial.Metrics) {
		t.Fatalf("publish after retry: %v", err)
	}
	for _, row := range current.Metrics {
		if row.Count != 2 || row.Min != "2026-07-01" || row.Max != "2026-07-02" {
			t.Fatal("publish lost a source hour or history bound")
		}
	}
	if built, err := db.RefreshMetricCatalog(ctx, reconcileAfter, 0); err != nil || built {
		t.Fatalf("unchanged generation was rebuilt: built=%t %v", built, err)
	}

	// A rolled back write preserves the durable generation.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := MarkMetricCatalogHoursChangedTx(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if built, err := db.RefreshMetricCatalog(ctx, reconcileAfter, 0); err != nil || built {
		t.Fatalf("rolled back generation became visible: built=%t %v", built, err)
	}
	db.InvalidateDateRangeAggregates("2026-07-01", "2026-07-01")
	if built, err := reader.RefreshMetricCatalog(ctx, reconcileAfter, 0); err != nil || !built {
		t.Fatalf("aggregate deletion not tracked: built=%t %v", built, err)
	}
	// Simulate an aggregate rebuilt by the old binary during a rollback.
	if _, err := db.pool.Exec(ctx, `UPDATE hourly_metrics SET hour='2026-07-03 00:00' WHERE metric_name='sleep_total'`); err != nil {
		t.Fatal(err)
	}
	if built, err := reader.RefreshMetricCatalog(ctx, reconcileAfter, 0); err != nil || built {
		t.Fatalf("unchanged generation was unexpectedly rebuilt: built=%t %v", built, err)
	}
	if built, err := reader.RefreshMetricCatalog(ctx, time.Now(), time.Hour); err != nil || !built {
		t.Fatalf("startup reconciliation missed untracked data: built=%t %v", built, err)
	}
	rows, err := reader.ReadMetricCatalog(ctx, false)
	if err != nil || !slices.ContainsFunc(rows, func(row MetricSummary) bool {
		return row.Name == "sleep_total" && row.Min == "2026-07-03" && row.Max == "2026-07-03"
	}) {
		t.Fatalf("startup catalog missed the old binary's cache update: %v", err)
	}
	if err := db.SaveSettings(map[string]string{metricCatalogKey: "{"}); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadMetricCatalog(ctx, false); !errors.Is(err, ErrMetricCatalogUnavailable) {
		t.Fatalf("corrupt catalog was exposed: %v", err)
	}
	if built, err := reader.RefreshMetricCatalog(ctx, reconcileAfter, 0); err != nil || !built {
		t.Fatalf("corrupt snapshot not rebuilt: built=%t %v", built, err)
	}
	readerPool.Close()
	if _, err := reader.ReadMetricCatalog(ctx, false); err == nil || errors.Is(err, ErrMetricCatalogUnavailable) {
		t.Fatalf("database outage was confused with missing snapshot: %v", err)
	}
}

type catalogTestPool struct {
	storagePool
	queried, resume chan struct{}
}

func (p *catalogTestPool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.storagePool.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &catalogTestTx{Tx: tx, queried: p.queried, resume: p.resume}, nil
}

type catalogTestTx struct {
	pgx.Tx
	queried, resume chan struct{}
}

func (tx *catalogTestTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if sql == compatibilityCatalogSQL() {
		close(tx.queried)
		select {
		case <-tx.resume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func TestMetricCatalogUnitEvidenceAndReadOnlyHistory(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	var recordID int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO health_records(processing_status) VALUES('complete') RETURNING id`).Scan(&recordID); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, unit, status string
		rawUnits           []string
	}{
		{"active_energy", "kcal", MetricUnitKnown, []string{"kcal", "kcal"}},
		{"blood_oxygen_saturation", "%", MetricUnitKnown, []string{"%"}},
		{"walking_running_distance", "", MetricUnitMixed, []string{"km", "mi"}},
		{"heart_rate", "", MetricUnitMixed, []string{"bpm", "count/min"}},
		{"missing_unit", "", MetricUnitUnknown, []string{"", "  "}},
		{"partly_missing", "", MetricUnitUnknown, []string{"m", ""}},
		{"cache_only", "", MetricUnitUnknown, nil},
		{"trimmed_unit", "m", MetricUnitKnown, []string{" m ", "m"}},
		{"six_minute_walking_test_distance", "m", MetricUnitKnown, []string{"m"}},
	}
	// The legacy alias is listed under its canonical series, and its raw
	// samples count as evidence for that series.
	if _, err := db.pool.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,min_val,max_val,sample_count) VALUES('six_min_walk_distance','2026-09-10 08:00','Synthetic',20,10,30,2)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points(health_record_id,metric_name,units,date,qty,source,quality) VALUES($1,'six_min_walk_distance','m','2026-09-10 08:02:00 +00:00',30,'Synthetic','ok')`, recordID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		if _, err := db.pool.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,min_val,max_val,sample_count) VALUES($1,'2026-09-10 08:00','Synthetic',20,10,30,2)`, tc.name); err != nil {
			t.Fatal(err)
		}
		for index, unit := range tc.rawUnits {
			if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points(health_record_id,metric_name,units,date,qty,source,quality) VALUES($1,$2,$3,$4,$5,'Synthetic','ok')`, recordID, tc.name, unit, []string{"2026-09-10 08:00:00 +00:00", "2026-09-10 08:01:00 +00:00"}[index], 10+index*20); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Historical raw-only evidence must prevent a confident unit even when
	// the cached portion happens to use a single, different unit.
	if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points(health_record_id,metric_name,units,date,qty,source,quality) VALUES($1,'active_energy','kJ','2020-01-01 08:00:00 +00:00',40,'Synthetic','ok')`, recordID); err != nil {
		t.Fatal(err)
	}
	cases[0].unit, cases[0].status = "", MetricUnitMixed
	before := metricCatalogHistory(t, db)
	valuesBefore, err := db.GetMetricData("active_energy", "2026-09-10", "2026-09-10 23:59:59", "day", "SUM")
	if err != nil {
		t.Fatal(err)
	}
	metrics, err := db.ListMetrics()
	if err != nil {
		t.Fatal(err)
	}
	if len(metrics) != len(cases) {
		t.Fatalf("catalogue has %d rows, want %d", len(metrics), len(cases))
	}
	byName := make(map[string]MetricSummary)
	for _, metric := range metrics {
		byName[metric.Name] = metric
	}
	for _, tc := range cases {
		metric, exists := byName[tc.name]
		if !exists || metric.Units != tc.unit || metric.UnitStatus != tc.status {
			t.Errorf("%s: %+v, want units=%q status=%s", tc.name, metric, tc.unit, tc.status)
		}
		if metric.Count != 1 || metric.Min != "2026-09-10" || metric.Max != "2026-09-10" {
			t.Errorf("%s: changed hourly catalogue count/dates: %+v", tc.name, metric)
		}
	}
	valuesAfter, err := db.GetMetricData("active_energy", "2026-09-10", "2026-09-10 23:59:59", "day", "SUM")
	if err != nil || !reflect.DeepEqual(valuesBefore, valuesAfter) {
		t.Fatalf("catalogue read changed numerical chart response: %v", err)
	}
	if !reflect.DeepEqual(before, metricCatalogHistory(t, db)) {
		t.Fatal("catalogue read changed raw or hourly history")
	}
	var plan []byte
	names := make([]string, len(cases))
	for i, tc := range cases {
		names[i] = tc.name
	}
	if err := db.pool.QueryRow(ctx, "EXPLAIN (ANALYZE, FORMAT JSON) "+metricUnitEvidenceQuery(), names).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(plan) || strings.Contains(string(plan), "SubPlan") {
		t.Fatal("unit evidence must be one batched query rather than correlated subqueries")
	}
	t.Logf("batch catalogue query plan verified for %d synthetic series", len(cases))
}

func metricCatalogHistory(t *testing.T, db *DB) [][]byte {
	t.Helper()
	var raw, hourly []byte
	if err := db.pool.QueryRow(context.Background(), `SELECT jsonb_agg(to_jsonb(p) ORDER BY metric_name,date,source) FROM metric_points p`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(context.Background(), `SELECT jsonb_agg(to_jsonb(h) ORDER BY metric_name,hour,source) FROM hourly_metrics h`).Scan(&hourly); err != nil {
		t.Fatal(err)
	}
	return [][]byte{raw, hourly}
}

func TestMetricCatalogBuildLockIsPerTenantSchema(t *testing.T) {
	tenantA, cleanupA := setupInboxTestDB(t, "catalog_lock_a")
	defer cleanupA()
	tenantB, cleanupB := setupInboxTestDB(t, "catalog_lock_b")
	defer cleanupB()
	ctx := t.Context()

	holder, err := tenantA.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	var held bool
	if err := holder.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(`+metricCatalogBuildLockSQL+`)`).Scan(&held); err != nil || !held {
		t.Fatalf("holder did not take tenant A catalog lock: held=%t err=%v", held, err)
	}

	if err := tenantA.PrepareMetricCatalog(ctx); !errors.Is(err, ErrMetricCatalogBusy) {
		t.Fatalf("tenant A rebuild while its own lock is held: %v", err)
	}
	buildCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := tenantB.PrepareMetricCatalog(buildCtx); err != nil {
		t.Fatalf("tenant B blocked by tenant A catalog lock: %v", err)
	}
}

func TestMetricCatalogProbeFailureKeepsOuterTransactionUsable(t *testing.T) {
	db, cleanup := setupInboxTestDB(t, "catalog_probe")
	defer cleanup()
	ctx := t.Context()

	err := db.runCacheTransaction(ctx, func(unit *DB) error {
		probeErr := unit.probeInSavepoint(ctx, func(probe *DB) error {
			_, err := probe.pool.Exec(ctx, `SELECT 1/0`)
			return err
		})
		if probeErr == nil {
			return errors.New("failing probe unexpectedly succeeded")
		}
		var one int
		if err := unit.pool.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
			return err
		}
		// A missing native view is an ordinary miss inside the same unit.
		if _, err := unit.nativeCatalogRelation(ctx, "tenant_native_metric_read_v1"); !errors.Is(err, ErrNativeCatalogUnavailable) {
			return fmt.Errorf("native relation probe in transaction: %v", err)
		}
		return unit.pool.QueryRow(ctx, `SELECT 2`).Scan(&one)
	})
	if err != nil {
		t.Fatalf("outer transaction aborted by probe: %v", err)
	}
}
