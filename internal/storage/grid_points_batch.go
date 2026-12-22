package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"

	"health-receiver/internal/health"
)

// gridPointsWindowDays is how far back the raw window of a date reads
// (rawMetricsFromPointsContext: [D-30, D], at most 30 days with a value).
const gridPointsWindowDays = 30

// gridPointsBatch holds the daily values rawMetricsFromPointsContext reads for
// a date without a daily_scores window, read once for the whole range of a
// grid pass. It is filled on the first such date, so a range where every date
// has a window never pays for it. Every query groups by date, so a date's value
// comes from exactly the points its own read selects.
type gridPointsBatch struct {
	db       *DB
	from, to string
	loaded   bool
	failed   bool
	values   map[string]map[string]float64 // metric -> date -> value
}

type gridPointsBatchKey struct{}

// gridPointsBatchDisabled makes every date read its own window (parity tests only).
var gridPointsBatchDisabled bool

// withGridPointsBatch arms the shared raw window read for a range wide enough
// to take the shared night read too.
func (s *DB) withGridPointsBatch(ctx context.Context, from, to string) context.Context {
	if gridPointsBatchDisabled || daysBetween(from, to) < gridNightBatchMinDays {
		return ctx
	}
	return context.WithValue(ctx, gridPointsBatchKey{}, &gridPointsBatch{db: s, from: from, to: to})
}

// gridPointsBatchFrom is the loaded batch of ctx when it covers date, else nil:
// the caller then reads the date's own window.
func gridPointsBatchFrom(ctx context.Context, db *DB, date string) *gridPointsBatch {
	b, _ := ctx.Value(gridPointsBatchKey{}).(*gridPointsBatch)
	if b == nil || b.db != db || date < b.from || date > b.to || b.failed {
		return nil
	}
	if !b.loaded {
		if err := b.load(ctx); err != nil {
			b.failed = true
			log.Printf("grid points window %s..%s: %v", b.from, b.to, err)
			return nil
		}
		b.loaded = true
	}
	return b
}

func (b *gridPointsBatch) load(ctx context.Context) error {
	b.values = map[string]map[string]float64{}
	lo := subtractDays(b.from, gridPointsWindowDays)
	read := func(metric, query string, args ...any) error {
		rows, err := b.db.pool.Query(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("%s: %w", metric, err)
		}
		m, err := collectDatedFloats(rows)
		if err != nil {
			return fmt.Errorf("%s: %w", metric, err)
		}
		b.values[metric] = m
		return nil
	}
	for _, metric := range []string{"sleep_total", "sleep_deep", "sleep_rem", "sleep_core", "sleep_unspecified", "sleep_awake",
		"active_energy", "apple_exercise_time", "night_sleep_total", "nap_total"} {
		if err := read(metric, fmt.Sprintf(`
			SELECT d, MAX(source_sum)
			FROM (
				SELECT SUBSTRING(date,1,10) AS d, source, SUM(qty) AS source_sum
				FROM metric_points
				WHERE metric_name = $1 AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3 AND %s AND quality = 'ok' %s
				GROUP BY d, source
			) sub
			GROUP BY d`, dailyMetricQuantityPredicate(metric), sleepDedupClause(metric)), metric, lo, b.to); err != nil {
			return err
		}
	}
	for _, metric := range []string{"heart_rate_variability", "resting_heart_rate", "blood_oxygen_saturation", "vo2_max",
		"respiratory_rate", "wrist_temperature"} {
		if err := read(metric, `
			SELECT SUBSTRING(date,1,10), AVG(qty)
			FROM metric_points
			WHERE metric_name = $1 AND SUBSTRING(date,1,10) >= $2 AND SUBSTRING(date,1,10) <= $3 AND qty > 0 AND quality = 'ok'
			GROUP BY 1`, metric, lo, b.to); err != nil {
			return err
		}
	}
	return read("step_count", "select day, source_total from ("+physicalStepTotalsSQL("substring(date,1,10) between $1 and $2",
		"hourly_metrics", "substring(hour,1,10) between $1 and $2")+") totals", lo, b.to)
}

// series is the window of date: its values of [date-days, date], most recent
// first, at most days of them.
func (b *gridPointsBatch) series(metric, date string, days int) []health.DatedSample {
	from := subtractDays(date, days)
	var out []health.DatedSample
	for d, v := range b.values[metric] {
		if d >= from && d <= date {
			out = append(out, health.DatedSample{Date: d, Val: v})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date > out[j].Date })
	if len(out) > days {
		out = out[:days]
	}
	return out
}

// Evaluations over an empty input. Most dates of an old history have no sleep,
// heart rate or HRV, and the formulas of such dates get the same input again
// and again. The evaluators below are functions of their arguments (they read
// no table), so inside one pass the result of an equal input is reused. A
// date inside the input is left out of the key only when the input holds no
// observation at all, so nothing in it can be placed relative to that date.

// gridEvalMemoDisabled turns the reuse off (parity tests only).
var gridEvalMemoDisabled bool

// evalMemoKey builds the key of one evaluation, "" when it must not be shared.
func evalMemoKey(kind string, args ...any) string {
	b, err := json.Marshal(args)
	if err != nil {
		return ""
	}
	return kind + string(b)
}

func gridEvalMemoGet[T any](ctx context.Context, db *DB, key string) (T, bool) {
	var zero T
	b := gridBatchFor(ctx, db)
	if key == "" || b == nil || gridEvalMemoDisabled {
		return zero, false
	}
	b.memoMu.Lock()
	defer b.memoMu.Unlock()
	v, ok := b.evals[key].(T)
	return v, ok
}

func gridEvalMemoPut(ctx context.Context, db *DB, key string, v any) {
	b := gridBatchFor(ctx, db)
	if key == "" || b == nil || gridEvalMemoDisabled {
		return
	}
	b.memoMu.Lock()
	defer b.memoMu.Unlock()
	if b.evals == nil {
		b.evals = map[string]any{}
	}
	b.evals[key] = v
}
