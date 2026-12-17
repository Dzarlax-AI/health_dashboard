package storage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ctxPool is a storagePool whose reads fail with the caller's ctx error,
// recording the contexts it was handed.
type ctxPool struct {
	storagePool
	seen []context.Context
}

type ctxErrRow struct{ err error }

func (r ctxErrRow) Scan(...any) error { return r.err }

func (p *ctxPool) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	p.seen = append(p.seen, ctx)
	return ctxErrRow{ctx.Err()}
}

func (p *ctxPool) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	p.seen = append(p.seen, ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("no database")
}

func (p *ctxPool) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	p.seen = append(p.seen, ctx)
	return pgconn.CommandTag{}, ctx.Err()
}

func TestInsightDayLookupsHonourCallerContext(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	pool := &ctxPool{}
	db := &DB{pool: pool}

	if _, err := db.GetSettingStrictContext(cancelled, "timezone"); !errors.Is(err, context.Canceled) {
		t.Fatalf("setting lookup ignored cancelled ctx: %v", err)
	}
	if got := db.GetSettingContext(cancelled, "timezone", "fb"); got != "fb" {
		t.Fatalf("cancelled lookup must yield the fallback, got %q", got)
	}
	if seen := db.MetricsLastSeenContext(cancelled, "heart_rate_variability"); len(seen) != 0 {
		t.Fatalf("cancelled freshness lookup must report nothing, got %v", seen)
	}
	if db.watchSilent(cancelled, time.Now()) {
		t.Fatal("unknown freshness is not evidence of silence")
	}
	if loc := db.reportTZLocationContext(cancelled); loc == nil {
		t.Fatal("nil location")
	}
	cfg := db.GetNotifyConfigContext(cancelled, NotifyConfig{Lang: "en", Timezone: "UTC", MorningWeekdayHour: 7})
	// Report hours are no longer read from settings: the fixed fallback stands.
	if cfg.Lang != "en" || cfg.MorningWeekdayHour != FallbackMorningHour {
		t.Fatalf("cancelled config read must fall back to defaults: %+v", cfg)
	}
	if len(pool.seen) == 0 {
		t.Fatal("no query reached the pool")
	}
	for i, c := range pool.seen {
		if c.Err() == nil {
			t.Fatalf("query %d ran on a context that is not the caller's cancelled one", i)
		}
	}
}

func TestLegacyWrappersUseBoundedContext(t *testing.T) {
	pool := &ctxPool{}
	db := &DB{pool: pool}
	db.MetricsLastSeen("heart_rate_variability")
	db.GetSetting("timezone", "")
	for i, c := range pool.seen {
		if _, ok := c.Deadline(); !ok {
			t.Fatalf("legacy wrapper query %d has no deadline", i)
		}
	}
}
