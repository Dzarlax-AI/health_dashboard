package storage

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// countingTx records every statement and savepoint a unit transaction issues.
type countingTx struct {
	pgx.Tx
	mu  *sync.Mutex
	log *[]string
}

func (c countingTx) record(s string) { c.mu.Lock(); *c.log = append(*c.log, s); c.mu.Unlock() }
func (c countingTx) Exec(ctx context.Context, sql string, a ...any) (pgconn.CommandTag, error) {
	c.record(sql)
	return c.Tx.Exec(ctx, sql, a...)
}
func (c countingTx) Query(ctx context.Context, sql string, a ...any) (pgx.Rows, error) {
	c.record(sql)
	return c.Tx.Query(ctx, sql, a...)
}
func (c countingTx) QueryRow(ctx context.Context, sql string, a ...any) pgx.Row {
	c.record(sql)
	return c.Tx.QueryRow(ctx, sql, a...)
}
func (c countingTx) Begin(ctx context.Context) (pgx.Tx, error) {
	c.record("SAVEPOINT")
	nested, err := c.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return countingTx{Tx: nested, mu: c.mu, log: c.log}, nil
}

func TestDecisionJournalResolvesCaptureOncePerTransaction(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()

	for _, tc := range []struct {
		name            string
		capture         bool
		wantSavepoints  int // for 5 calculator calls (disabled: only the first, probing, call)
		wantProbes      int // disabled re-checks the flag on every call, without a savepoint
		wantCapturedIn5 int
	}{
		{"disabled", false, 1, 5, 0}, // one savepoint: the first probe only
		{"enabled", true, 5, 1, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.pool.Exec(ctx, `DELETE FROM settings WHERE key=$1`, SettingDecisionCapture); err != nil {
				t.Fatal(err)
			}
			if tc.capture {
				if _, err := db.pool.Exec(ctx, `INSERT INTO settings(key,value) VALUES($1,'true')`, SettingDecisionCapture); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.pool.Exec(ctx, `SELECT 1 FROM hdbt_decision_inputs LIMIT 0`); err != nil {
				t.Skipf("decision journal table unavailable: %v", err)
			}
			var log []string
			var mu sync.Mutex
			tx, err := db.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			unit := &DB{pool: &cacheTransaction{Tx: countingTx{Tx: tx, mu: &mu, log: &log}, ctx: ctx}}
			captured := 0
			for i := 0; i < 5; i++ {
				v, err := withDecisionJournal(ctx, unit, func(h *DB, capture bool) (int, error) {
					var one int
					if err := h.pool.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
						return 0, err
					}
					if capture {
						captured++
					}
					return one, nil
				})
				if err != nil || v != 1 {
					t.Fatalf("call %d = (%d, %v)", i, v, err)
				}
			}
			probes, savepoints := 0, 0
			for _, q := range log {
				if q == "SAVEPOINT" {
					savepoints++
				}
				if strings.Contains(q, "hdbt_decision_inputs") && strings.Contains(q, "current_setting") {
					probes++
				}
			}
			if probes != tc.wantProbes || savepoints != tc.wantSavepoints || captured != tc.wantCapturedIn5 {
				t.Fatalf("probes=%d savepoints=%d captured=%d, want %d/%d/%d", probes, savepoints, captured, tc.wantProbes, tc.wantSavepoints, tc.wantCapturedIn5)
			}
		})
	}
}

// A flag written earlier in the same cache transaction must be observed by
// later calculators in that unit, in both directions.
func TestDecisionJournalSeesFlagWrittenInSameTransaction(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `SELECT 1 FROM hdbt_decision_inputs LIMIT 0`); err != nil {
		t.Skipf("decision journal table unavailable: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM settings WHERE key=$1`, SettingDecisionCapture); err != nil {
		t.Fatal(err)
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	call := func() bool {
		t.Helper()
		var got bool
		if _, err := withDecisionJournal(ctx, unit, func(_ *DB, capture bool) (int, error) {
			got = capture
			return 1, nil
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	set := func(v string) {
		t.Helper()
		if _, err := tx.Exec(ctx, `INSERT INTO settings(key,value) VALUES($1,$2) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, SettingDecisionCapture, v); err != nil {
			t.Fatal(err)
		}
	}
	if call() {
		t.Fatal("captured before the flag was set")
	}
	set("true")
	if !call() {
		t.Fatal("flag enabled inside the transaction was not observed")
	}
}
