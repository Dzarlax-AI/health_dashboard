package storage

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"health-receiver/internal/health"
)

type flightPool struct {
	storagePool
	date, zone string
	writeErr   error
}

type flightRow func(...any) error

func (r flightRow) Scan(dst ...any) error { return r(dst...) }

func (p *flightPool) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	return flightRow(func(dst ...any) error {
		// Reject any settings read without a primary-key equality predicate.
		if strings.Count(query, "FROM settings") != 4 || strings.Count(query, "FROM settings WHERE key = ") != 4 || !reflect.DeepEqual(args, []any{cacheMaintenanceSettingKey, SleepRolloutModeSetting, sleepRolloutPublicationSetting}) {
			return errors.New("unbounded settings read")
		}
		*dst[0].(*string), *dst[1].(*string) = p.date, p.zone
		return nil
	})
}

func (p *flightPool) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("INSERT 0 1"), p.writeErr
}

func TestCancelledBriefingWaitersDoNotAllocate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g briefingFlights
		release := make(chan struct{})
		read := func(context.Context) (*health.BriefingResponse, error) { <-release; return nil, nil }
		go g.wait(t.Context(), "same", read)
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		// Join the still-running flight directly. Any channel or registration
		// allocated on this path would scale with the number of abandoned callers.
		allocs := testing.AllocsPerRun(10000, func() {
			if _, err := g.wait(ctx, "same", read); err != context.Canceled {
				t.Fatal(err)
			}
		})
		close(release)
		if allocs != 0 {
			t.Fatalf("cancelled waiters allocated %v objects per join", allocs)
		}
	})
}

func TestBriefingFlightSharing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &flightPool{date: "2026-12-12", zone: "UTC"}
		db := &DB{pool: p}
		release := make(chan struct{})
		var calls atomic.Int32
		read := func(ctx context.Context) (*health.BriefingResponse, error) {
			calls.Add(1)
			<-release
			return &health.BriefingResponse{RawMetrics: &health.RawMetrics{HRV: []float64{42}},
				EnergyBank: &health.EnergyBank{SnapshotComponents: map[string]float64{"load": 3}}}, ctx.Err()
		}
		first, cancel := context.WithCancel(t.Context())
		firstErr := make(chan error, 1)
		go func() {
			_, err := db.readBriefingFlight(first, "en", false, read)
			firstErr <- err
		}()
		synctest.Wait()
		timings := &StageTimings{}
		other := WithStageTimings(t.Context(), timings)
		results := make(chan *health.BriefingResponse, 2)
		for range 2 {
			go func() {
				r, err := db.readBriefingFlight(other, "en", false, read)
				if err != nil {
					t.Errorf("waiter: %v", err)
				}
				results <- r
			}()
		}
		synctest.Wait()
		cancel()
		if err := <-firstErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled first caller: %v", err)
		}
		close(release)
		a, b := <-results, <-results
		if calls.Load() != 1 || a == nil || b == nil {
			t.Fatalf("calls=%d, missing result=%t", calls.Load(), a == nil || b == nil)
		}
		a.RawMetrics.HRV[0] = 99
		a.EnergyBank.SnapshotComponents["load"] = 100
		if b.RawMetrics.HRV[0] != 42 || b.EnergyBank.SnapshotComponents["load"] != 3 {
			t.Fatal("shared mutable briefing fields")
		}
		if !strings.Contains(timings.LogFields(), "coalesced_ms=") || !strings.Contains(timings.ServerTimingHeader(0), "coalesced;dur=") {
			t.Fatal("missing shared flight timing")
		}
		if _, err := db.readBriefingFlight(t.Context(), "en", false, read); err != nil || calls.Load() != 2 {
			t.Fatalf("later read reused success: calls=%d err=%v", calls.Load(), err)
		}
	})
}

func TestBriefingFlightIdentity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &flightPool{date: "2026-12-12", zone: "UTC"}
		db := &DB{pool: p}
		release := make(chan struct{})
		var calls atomic.Int32
		start := func(db *DB, lang string, strict bool) {
			go func() {
				_, err := db.readBriefingFlight(t.Context(), lang, strict, func(context.Context) (*health.BriefingResponse, error) {
					calls.Add(1)
					<-release
					return nil, nil
				})
				if err != nil {
					t.Error(err)
				}
			}()
			synctest.Wait()
		}
		start(db, "en", false)
		start(&DB{pool: p}, "en", false)
		start(db, "ru", false)
		start(db, "en", true)
		p.date = "2026-12-13"
		start(db, "en", false)
		before := db.briefingEpoch.Load()
		p.writeErr = errors.New("write failed")
		prompt := func() error {
			return db.SaveCheckinPrompted(p.date, CheckinSourceInbox, time.Now(), time.Now().Add(time.Hour))
		}
		if prompt() == nil || db.briefingEpoch.Load() != before {
			t.Fatal("failed check-in changed epoch")
		}
		p.writeErr = nil
		if err := prompt(); err != nil || db.briefingEpoch.Load() == before {
			t.Fatalf("successful check-in did not invalidate: %v", err)
		}
		start(db, "en", false)
		p.zone = "Europe/Belgrade"
		start(db, "en", false)
		time.Sleep(24 * time.Hour)
		start(db, "en", false)
		close(release)
		synctest.Wait()
		if calls.Load() != 8 {
			t.Fatalf("expected eight independent reads, got %d", calls.Load())
		}
	})
}

func TestBriefingFlightError(t *testing.T) {
	db := &DB{pool: &flightPool{zone: "UTC"}}
	failure := errors.New("read failed")
	calls := 0
	for range 2 {
		_, err := db.readBriefingFlight(t.Context(), "en", false, func(context.Context) (*health.BriefingResponse, error) {
			calls++
			return nil, failure
		})
		if !errors.Is(err, failure) {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatal("reused an earlier failure")
	}
}

func TestBriefingFlightTransactionBypass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		unit := &DB{pool: &cacheTransaction{ctx: ctx}}
		release := make(chan struct{})
		var calls atomic.Int32
		for range 2 {
			go func() {
				_, err := unit.readBriefingFlight(ctx, "en", false, func(got context.Context) (*health.BriefingResponse, error) {
					if got != ctx {
						t.Error("detached transaction context")
					}
					calls.Add(1)
					<-release
					return nil, nil
				})
				if err != nil {
					t.Error(err)
				}
			}()
		}
		synctest.Wait()
		close(release)
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatal("transaction joined a flight")
		}
	})
}

// A new reference type or private field requires an explicit cloning rule.
func TestBriefingCloneSupportsResponseTree(t *testing.T) {
	var check func(reflect.Type)
	check = func(typ reflect.Type) {
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice:
			check(typ.Elem())
		case reflect.Map:
			if typ.Key().Kind() != reflect.String {
				t.Fatalf("unsupported map key in %v", typ)
			}
			check(typ.Elem())
		case reflect.Struct:
			if typ == reflect.TypeFor[time.Time]() {
				return
			}
			for i := range typ.NumField() {
				f := typ.Field(i)
				if !f.IsExported() {
					t.Fatalf("unhandled private field %v.%s", typ, f.Name)
				}
				check(f.Type)
			}
		case reflect.Array:
			if typ.Elem().Kind() != reflect.Float64 {
				t.Fatalf("unhandled array %v", typ)
			}
		case reflect.Bool, reflect.String, reflect.Int, reflect.Int64, reflect.Float64, reflect.Uint8:
		default:
			t.Fatalf("unhandled briefing type %v", typ)
		}
	}
	check(reflect.TypeFor[health.BriefingResponse]())
}
