package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"time"

	"golang.org/x/sync/singleflight"

	"health-receiver/internal/health"
)

// Each tenant DB owns its group. A replacement pool (even for the same
// schema) cannot join a read started on an earlier handle.
type briefingFlights struct{ singleflight.Group }

// Use row versions so changes to any tenant setting split a flight without
// reading secret setting values into the key. Unrelated writes can split one
// too. This admission read does not change the consistency of the calculation.
func (s *DB) briefingFlightKey(parent context.Context, lang string, strict bool) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	const query = `SELECT COALESCE((` + latestBriefingDateSQL + `), ''),
		COALESCE(MAX(value) FILTER (WHERE key = 'timezone'), ''),
		md5(COALESCE(string_agg(length(key)::text || ':' || key || ':' || xmin::text, ',' ORDER BY key), ''))
		FROM settings`
	var observed, zone, settings string
	if err := s.pool.QueryRow(ctx, query).Scan(&observed, &zone, &settings); err != nil {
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
	return fmt.Sprintf("%q/%q/%q/%q/%q/%t/%s/%v", lang, today, observed, sleepDay, loc.String(), strict, settings, SleepRolloutFlagsFromEnv()), nil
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
	done := g.DoChan(key, func() (value any, err error) {
		// DoChan runs in a new goroutine outside HTTP panic recovery.
		defer func() {
			if recover() != nil {
				err = errors.New("panic during health briefing computation")
			}
		}()
		return read(context.WithoutCancel(ctx))
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if result.Shared {
			StageTimingsFrom(ctx).Add("coalesced", time.Since(start))
		}
		if result.Err != nil {
			return nil, result.Err
		}
		response := result.Val.(*health.BriefingResponse)
		if !result.Shared || response == nil {
			return response, nil
		}
		return cloneBriefingValue(reflect.ValueOf(response)).Interface().(*health.BriefingResponse), nil
	}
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
