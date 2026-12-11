package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"health-receiver/internal/health"
)

// Each tenant DB owns its group. A replacement pool (even for the same
// schema) cannot join a read started on an earlier handle.
type briefingFlights struct {
	mu     sync.Mutex
	active map[string]*briefingFlight
}

type briefingFlight struct {
	done     chan struct{}
	response *health.BriefingResponse
	err      error
	shared   bool
}

// Publish invalidation only after a write becomes visible to other callers.
func (s *DB) commitBriefingWrite(ctx context.Context, tx pgx.Tx) error {
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.briefingEpoch.Add(1)
	return nil
}

func (s *DB) execBriefingWrite(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := s.pool.Exec(ctx, sql, args...)
	if err == nil && tag.RowsAffected() > 0 {
		s.briefingEpoch.Add(1)
	}
	return tag, err
}

func (s *DB) briefingFlightKey(parent context.Context, lang string, strict bool) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	epoch := s.briefingEpoch.Load()
	const query = `SELECT COALESCE((` + latestBriefingDateSQL + `), ''),
		COALESCE((SELECT value FROM settings WHERE key = 'timezone'), ''),
		COALESCE((SELECT xmin::text FROM settings WHERE key = $1), ''),
		COALESCE((SELECT xmin::text FROM settings WHERE key = $2), ''),
		COALESCE((SELECT xmin::text FROM settings WHERE key = $3), '')`
	// Maintenance and the sleep rollout CLI can publish outside this process.
	// Probe just their journal and switch rows by primary key.
	var observed, zone, maintenance, mode, publication string
	if err := s.pool.QueryRow(ctx, query, cacheMaintenanceSettingKey, SleepRolloutModeSetting, sleepRolloutPublicationSetting).Scan(&observed, &zone, &maintenance, &mode, &publication); err != nil {
		return "", err
	}
	if zone == "" {
		zone = os.Getenv("REPORT_TZ")
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.UTC
	}
	today := time.Now().In(loc).Format(time.DateOnly)
	var sleepDay string
	if s.sleepRolloutTenant {
		if err := s.pool.QueryRow(ctx, `SELECT COALESCE(MAX(wake_date)::text,'') FROM sleep_rollout_daily WHERE wake_date <= $1::date`, today).Scan(&sleepDay); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%q/%q/%q/%q/%q/%t/%d/%s/%s/%s/%v", lang, today, observed, sleepDay, loc.String(), strict, epoch, maintenance, mode, publication, SleepRolloutFlagsFromEnv()), nil
}

func (s *DB) readBriefingFlight(ctx context.Context, lang string, strict bool, read func(context.Context) (*health.BriefingResponse, error)) (*health.BriefingResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.concurrentReads() {
		return read(ctx)
	}
	key, err := s.briefingFlightKey(ctx, lang, strict)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Preserve the original read and its error/fallback semantics when
		// the identity cannot be established. Use a private group.
		return new(briefingFlights).wait(ctx, "", read)
	}
	return s.briefingFlights.wait(ctx, key, read)
}

func (g *briefingFlights) wait(ctx context.Context, key string, read func(context.Context) (*health.BriefingResponse, error)) (*health.BriefingResponse, error) {
	start := time.Now()
	g.mu.Lock()
	f := g.active[key]
	if f == nil {
		if g.active == nil {
			g.active = make(map[string]*briefingFlight)
		}
		f = &briefingFlight{done: make(chan struct{})}
		g.active[key] = f
		go g.run(context.WithoutCancel(ctx), key, f, read)
	} else {
		f.shared = true
	}
	g.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-f.done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if f.shared {
			StageTimingsFrom(ctx).Add("coalesced", time.Since(start))
		}
		if f.err != nil {
			return nil, f.err
		}
		response := f.response
		if !f.shared || response == nil {
			return response, nil
		}
		return cloneBriefingValue(reflect.ValueOf(response)).Interface().(*health.BriefingResponse), nil
	}
}

func (g *briefingFlights) run(ctx context.Context, key string, f *briefingFlight, read func(context.Context) (*health.BriefingResponse, error)) {
	defer func() {
		if recover() != nil {
			f.err = errors.New("panic during health briefing computation")
		}
		g.mu.Lock()
		delete(g.active, key)
		close(f.done)
		g.mu.Unlock()
	}()
	f.response, f.err = read(ctx)
}

// BriefingResponse is an acyclic tree of data structs. Copy the Go values
// including internal fields omitted by JSON and preserve empty vs nil slices.
func cloneBriefingValue(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			out := reflect.New(v.Type().Elem())
			out.Elem().Set(cloneBriefingValue(v.Elem()))
			return out
		}
	case reflect.Struct:
		if v.Type() != reflect.TypeFor[time.Time]() {
			out := reflect.New(v.Type()).Elem()
			for i := range v.NumField() {
				out.Field(i).Set(cloneBriefingValue(v.Field(i)))
			}
			return out
		}
	case reflect.Slice:
		if !v.IsNil() {
			out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			for i := range v.Len() {
				out.Index(i).Set(cloneBriefingValue(v.Index(i)))
			}
			return out
		}
	case reflect.Map:
		if !v.IsNil() {
			out := reflect.MakeMapWithSize(v.Type(), v.Len())
			for it := v.MapRange(); it.Next(); {
				out.SetMapIndex(it.Key(), cloneBriefingValue(it.Value()))
			}
			return out
		}
	}
	return v
}
