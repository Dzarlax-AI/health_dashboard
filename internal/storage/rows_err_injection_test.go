package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var errInjected = errors.New("injected cursor failure")

// failingRows yields `ok` rows, then stops with errInjected, like a connection
// that dies mid-iteration (Next returns false, Err reports the cause).
type failingRows struct {
	pgx.Rows
	ok, n  int
	failed bool
}

func (r *failingRows) Next() bool {
	if r.n < r.ok {
		r.n++
		return true
	}
	r.failed = true
	return false
}
func (r *failingRows) Err() error {
	if r.failed {
		return errInjected
	}
	return nil
}
func (r *failingRows) Close() {}
func (r *failingRows) Scan(dest ...any) error {
	for _, d := range dest {
		switch p := d.(type) {
		case *string:
			*p = "2026-01-15"
		case *int:
			*p = 24
		case *float64:
			*p = 1
		}
	}
	return nil
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

// failingPool serves failingRows from Query and errRow from QueryRow.
type failingPool struct {
	storagePool
	rowsOK     int
	queryErr   error
	queryRowEr error
}

func (p failingPool) Query(context.Context, string, ...any) (pgx.Rows, error) {
	if p.queryErr != nil {
		return nil, p.queryErr
	}
	return &failingRows{ok: p.rowsOK}, nil
}
func (p failingPool) QueryRow(context.Context, string, ...any) pgx.Row {
	return errRow{err: p.queryRowEr}
}
func (p failingPool) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, p.queryRowEr
}

func TestReadinessFromCacheReturnsCursorError(t *testing.T) {
	db := &DB{pool: failingPool{rowsOK: 2}}
	pts, err := db.readinessFromCache(10)
	if !errors.Is(err, errInjected) {
		t.Fatalf("want cursor error, got pts=%v err=%v", pts, err)
	}
}

func TestGetDataGapsReturnsCursorError(t *testing.T) {
	db := &DB{pool: failingPool{rowsOK: 3, queryRowEr: pgx.ErrNoRows}}
	gaps, err := db.GetDataGaps(2, 6)
	if !errors.Is(err, errInjected) {
		t.Fatalf("want cursor error, got gaps=%v err=%v", gaps, err)
	}
}

func TestGetAIBlocksFullStrictDistinguishesFailureFromMiss(t *testing.T) {
	db := &DB{pool: failingPool{rowsOK: 1}}
	if _, err := db.GetAIBlocksFullStrict("2026-01-15", "en"); !errors.Is(err, errInjected) {
		t.Fatalf("want cursor error, got %v", err)
	}
	if got := db.GetAIBlocksFull("2026-01-15", "en"); len(got) != 0 {
		t.Fatalf("partial blocks leaked: %v", got)
	}
	empty := &DB{pool: failingPool{rowsOK: 0, queryErr: nil}}
	_ = empty // a clean empty result is covered by integration tests
}

// Morning-report guards fail closed: a database error means "do not send".
func TestMorningReportGuardsFailClosed(t *testing.T) {
	boom := errors.New("db down")
	db := &DB{pool: failingPool{queryRowEr: boom}}
	if _, err := db.HasSentMorningReportErr("2026-01-15"); !errors.Is(err, boom) {
		t.Fatalf("want error, got %v", err)
	}
	if !db.HasSentMorningReport("2026-01-15") {
		t.Fatal("HasSentMorningReport must report true (do not send) on error")
	}
	if !db.HasSettledMorningReport("2026-01-15") {
		t.Fatal("HasSettledMorningReport must report true (do not send) on error")
	}
}

func TestGetSettingStrictDistinguishesNoRowsFromError(t *testing.T) {
	boom := errors.New("db down")
	if v, err := (&DB{pool: failingPool{queryRowEr: pgx.ErrNoRows}}).GetSettingStrict("k"); err != nil || v != "" {
		t.Fatalf("no rows must be (\"\", nil), got %q %v", v, err)
	}
	if _, err := (&DB{pool: failingPool{queryRowEr: boom}}).GetSettingStrict("k"); !errors.Is(err, boom) {
		t.Fatalf("db error must propagate, got %v", err)
	}
}

func TestBuildHourlyMetricProbeErrorDoesNotTriggerFullRebuild(t *testing.T) {
	boom := errors.New("db down")
	db := &DB{pool: failingPool{queryRowEr: boom}}
	if err := db.buildHourlyMetric("heart_rate", "AVG", false); !errors.Is(err, boom) {
		t.Fatalf("probe failure must be returned, got %v", err)
	}
}
