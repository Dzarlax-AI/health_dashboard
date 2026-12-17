package storage

import (
	"context"
	"strconv"
	"strings"
)

// Stage 6д: in a grid pass the awake heart-rate baseline of every date reads
// the hour values of the 30 awake windows before it, and neighbouring dates
// share 29 of them. The hour values of one window depend only on that
// window's points, so the pass reads each window once and the baseline of a
// date is evaluated over the union of its windows' hour values, with the same
// stats, clock and result statements. That union equals the hours
// hrAwakeBaselineSQL forms over all windows together unless two windows put
// points into the same hour (an hour's buckets, or one point, would then be
// merged across windows): such a date reads its windows together as before.

// hrAwakeWindowHoursSQL is hrAwakeBaselineSQL for one window, keeping every
// hour its points touch (epoch seconds) besides the scored hour values.
var hrAwakeWindowHoursSQL = func() string {
	const tail = "\tSELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY bucket_value) AS value,"
	i := strings.Index(hrAwakeBaselineSQL, tail)
	if i < 0 {
		panic("hrAwakeBaselineSQL changed: update hrAwakeWindowHoursSQL")
	}
	return hrAwakeBaselineSQL[:i] + `, hours AS (
	    SELECT hour_bucket, percentile_cont(0.5) WITHIN GROUP (ORDER BY bucket_value) AS value,
	           MAX(clock COLLATE "C") AS clock, COUNT(*) AS buckets
	      FROM five_min GROUP BY hour_bucket
	)
	SELECT coalesce(array_agg(value ORDER BY hour_bucket) FILTER (WHERE buckets >= ` + strconv.Itoa(MinBucketsPerHour) + `), '{}'),
	       coalesce(array_agg(clock ORDER BY hour_bucket) FILTER (WHERE buckets >= ` + strconv.Itoa(MinBucketsPerHour) + `), '{}'),
	       coalesce(array_agg(extract(epoch from hour_bucket)::bigint ORDER BY hour_bucket), '{}')
	  FROM hours`
}()

// awakeWindowHours is the scored hour values of one awake window and every
// hour its points touch.
type awakeWindowHours struct {
	values  []float64
	clocks  []string
	touched []int64
}

func (b *gridNightBatch) windowHours(ctx context.Context, lo, hi string) (awakeWindowHours, error) {
	key := lo + "|" + hi
	b.memoMu.Lock()
	if v, ok := b.windows[key]; ok {
		b.memoMu.Unlock()
		return v, nil
	}
	b.memoMu.Unlock()
	var v awakeWindowHours
	if err := b.db.pool.QueryRow(ctx, hrAwakeWindowHoursSQL, []string{lo}, []string{hi}).Scan(&v.values, &v.clocks, &v.touched); err != nil {
		return v, err
	}
	b.memoMu.Lock()
	if b.windows == nil {
		b.windows = map[string]awakeWindowHours{}
	}
	b.windows[key] = v
	b.memoMu.Unlock()
	return v, nil
}

// awakeBaselineFromWindows returns the sample source of the awake baseline
// over the windows starts/ends from the pass memo, or ok=false when the pass
// has no batch or two windows share an hour.
func (s *DB) awakeBaselineFromWindows(ctx context.Context, starts, ends []string) (source string, args []any, ok bool, err error) {
	batch := gridBatchFor(ctx, s)
	if batch == nil {
		return "", nil, false, nil
	}
	var values []float64
	var clocks []string
	seen := map[int64]bool{}
	for i := range starts {
		w, err := batch.windowHours(ctx, starts[i], ends[i])
		if err != nil {
			return "", nil, false, err
		}
		for _, h := range w.touched {
			if seen[h] {
				return "", nil, false, nil
			}
			seen[h] = true
		}
		values = append(values, w.values...)
		clocks = append(clocks, w.clocks...)
	}
	if values == nil {
		values, clocks = []float64{}, []string{}
	}
	return `select v, c from unnest($1::float8[], $2::text[]) as u(v, c)`, []any{values, clocks}, true, nil
}
