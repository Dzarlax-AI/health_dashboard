package storage

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// lookupRollbackPool starts every transaction through a wrapper whose optional
// readiness publication lookup fails with a deadlock, at the top level and in
// every savepoint, like the lookup of a live sleep-rollout snapshot can.
type lookupRollbackPool struct {
	storagePool
	fired *atomic.Int32
}

func (p lookupRollbackPool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.storagePool.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &lookupRollbackTx{Tx: tx, fired: p.fired}, nil
}

type lookupRollbackTx struct {
	pgx.Tx
	fired *atomic.Int32
}

func (x *lookupRollbackTx) Begin(ctx context.Context) (pgx.Tx, error) {
	nested, err := x.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &lookupRollbackTx{Tx: nested, fired: x.fired}, nil
}

func (x *lookupRollbackTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "join hdbt_decision_results r on r.metric='readiness'") {
		x.fired.Add(1)
		return nil, &pgconn.PgError{Code: "40P01", Message: "injected deadlock"}
	}
	return x.Tx.Query(ctx, sql, args...)
}

// The live sleep-rollout history reads inside a read-only *cacheTransaction
// snapshot. That wrapper is not a maintenance unit: a 40P01 from the optional
// publication lookup (its savepoint rolled back cleanly) falls back to the local
// scorer instead of failing the request.
func TestSleepRolloutHistorySnapshotFallsBackOnLookupRollback(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := t.Context()
	const date = "2026-03-31"
	t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_EARLY_OBSERVATIONS_ENABLED", "1")
	t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "")
	if err := db.EnsureTenantIdentity(ctx, uuid.New(), uuid.New()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores(date,hrv_avg,rhr_avg,sleep_total)
		SELECT ($1::date-i)::text,42+i%3,60+i%4,7.5 FROM generate_series(0,29) i`, date); err != nil {
		t.Fatal(err)
	}
	receipt := insertTestRawRecord(t, db, "live-snapshot-history")
	for _, m := range []struct {
		name, unit string
		qty        float64
	}{{"heart_rate_variability", "ms", 45}, {"resting_heart_rate", "count/min", 58}, {"sleep_total", "hr", 7.5}} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points (health_record_id, metric_name, units, date, qty, source, quality)
			SELECT $1, $2, $3, to_char($4::date-i, 'YYYY-MM-DD')||' 06:40:00 +0000', $5::float8+i%3, 'Apple Watch', 'ok' FROM generate_series(0,39) i`,
			receipt, m.name, m.unit, date, m.qty); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source) VALUES('step_count',$1,'fixture')`, date+" 07:00:00"); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(sleepGoProjection{From: date, Through: date, Sources: []string{"watch", "ring"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSettings(map[string]string{SleepRolloutModeSetting: "prepare", SleepGoProjectionSetting: string(raw)}); err != nil {
		t.Fatal(err)
	}
	snapshotHistory := func(pool storagePool) ([]byte, error) {
		rollout := &DB{pool: pool, sleepRolloutTenant: true}
		var out []byte
		handled, err := rollout.withActiveSleepRollout(ctx, func(unit *DB, publication SleepRolloutPublication) error {
			points, err := unit.servedSleepReadinessHistory(ctx, publication, 7)
			if err != nil {
				return err
			}
			out, err = json.Marshal(points)
			return err
		})
		if err == nil && !handled {
			t.Fatal("the rollout snapshot did not handle the history read")
		}
		return out, err
	}
	want, err := snapshotHistory(db.pool)
	if err != nil {
		t.Fatalf("baseline snapshot history: %v", err)
	}
	fired := &atomic.Int32{}
	got, err := snapshotHistory(lookupRollbackPool{storagePool: db.pool, fired: fired})
	if err != nil {
		t.Fatalf("a live snapshot read must fall back on 40P01, got %v", err)
	}
	if fired.Load() == 0 {
		t.Fatal("the injected publication lookup failure never fired")
	}
	if string(got) != string(want) {
		t.Fatalf("fallback history %s, want local %s", got, want)
	}
}
