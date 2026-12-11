package storage

import (
	"context"
	"log"
	"time"
)

// HourlyHRStat is one row of the per-hour HR series that feeds v2.2
// `sustained_hr_load` (STRESS_MEASUREMENT.md §4.4).
//
//   - Median5minMinHR: the hour estimate, the median of per-5-minute
//     bucket values within the hour, a bucket being the median of its
//     per-minute medians (the field keeps its historical
//     name; until AuxiliaryCacheVersion 6 it was the median of 5-minute
//     minima). The minimum of a bucket depends on how many samples the
//     bucket holds (the minimum of five 1/min samples sits below a single
//     1/5min sample), so the old estimate fell as the sampling rate rose.
//     A bucket median is a consistent estimate of the bucket's level at
//     any density, and the median over buckets weights every covered
//     5 minutes equally, so a dense workout stretch does not outweigh
//     sparse hours; both medians still reject a single postural spike.
//     The reference implementation is hourEstimate (tests).
//   - SampleCount: raw HR samples in the hour after `quality='ok'`
//     filter.
//   - Buckets5Min: distinct 5-min buckets with at least one sample.
//     Max 12; below `MinBucketsPerHour` the hour is too sparse for a
//     stable median and CoverageOK is false.
//   - CoverageOK: Buckets5Min >= MinBucketsPerHour. Caller aggregates
//     coverage_ok=true rows for the §4.4 MIN_COVERAGE = 8h gate.
type HourlyHRStat struct {
	Hour            time.Time
	Median5minMinHR float64
	SampleCount     int
	Buckets5Min     int
	CoverageOK      bool
}

// MinBucketsPerHour is the per-hour density threshold below which the
// median of 5-min bucket medians is statistically unreliable. 3 of 12 possible
// buckets = at least 15 minutes of HR coverage in the hour, enough for
// a stable median. Bumping this tightens what counts as "real" hours
// for the §4.4 sustained-load integral.
const MinBucketsPerHour = 3

// HourlyHRSeriesForAwakeWindow returns one row per hour in the awake
// window for `date`. Hours with no HR samples are emitted with
// SampleCount=0 / CoverageOK=false so the caller sees the full
// awake-window shape without having to plumb gaps.
//
// Awake window is resolved via `WakeTimeForDate(date, loc)` — same
// source of truth as `HRCoverageHours` and the upcoming §4.4
// SustainedHRLoad consumer.
//
// Returns (rows, ok). ok=false on hard DB error or unparseable
// `date`. An empty slice with ok=true means the awake window is
// zero-width (degenerate wake==onset) — caller should fall back to
// v2.0 drain for the day.
//
// `loc` must be the tenant's REPORT_TZ.
func (s *DB) HourlyHRSeriesForAwakeWindow(date string, loc *time.Location) ([]HourlyHRStat, bool) {
	ctx, cancel := longCtx()
	defer cancel()
	rows, ok, _ := s.HourlyHRSeriesForAwakeWindowContext(ctx, date, loc)
	return rows, ok
}

func (s *DB) HourlyHRSeriesForAwakeWindowContext(ctx context.Context, date string, loc *time.Location) ([]HourlyHRStat, bool, error) {
	if loc == nil {
		loc = time.UTC
	}
	d, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return nil, false, err
	}

	wakeHour, onsetHour, _, _, err := s.WakeTimeForDateContext(ctx, date, loc)
	if err != nil {
		return nil, false, err
	}
	awakeStart, awakeEnd := resolveAwakeBounds(d, wakeHour, onsetHour, loc)
	if !awakeEnd.After(awakeStart) {
		return []HourlyHRStat{}, true, nil
	}

	const dateLayout = "2006-01-02 15:04:05 -0700"
	startStr := awakeStart.In(loc).Format(dateLayout)
	endStr := awakeEnd.In(loc).Format(dateLayout)

	// Two-stage bucketing:
	//   1. Each row → 5-min bucket id = date_trunc('hour') + floor(min/5)*5
	//      GROUP BY (hour_bucket, bucket5) → median of the per-minute sample
	//      medians per 5-min slice, and a per-bucket sample count.
	//   2. GROUP BY hour_bucket → percentile_cont over the bucket medians
	//      for Median5minMinHR; COUNT(distinct bucket5) for Buckets5Min;
	//      SUM(samples) for total SampleCount.
	//
	// `date::timestamptz` parses the TEXT date column ("YYYY-MM-DD
	// HH:MM:SS ±TZ" — Apple Health convention). Postgres handles the
	// offset correctly; date_trunc('hour') then operates in UTC, but
	// we re-attach loc when scanning into Go.
	rows, err := s.pool.Query(ctx, hourlyHRSeriesSQL, startStr, endStr)
	if err != nil {
		log.Printf("HourlyHRSeriesForAwakeWindow %s: %v", date, err)
		return nil, false, err
	}
	defer rows.Close()

	stats := make(map[time.Time]HourlyHRStat)
	for rows.Next() {
		var hour time.Time
		var med float64
		var buckets, samples int
		if err := rows.Scan(&hour, &med, &buckets, &samples); err != nil {
			log.Printf("HourlyHRSeriesForAwakeWindow scan %s: %v", date, err)
			return nil, false, err
		}
		hour = hour.In(loc).Truncate(time.Hour)
		stats[hour] = HourlyHRStat{
			Hour:            hour,
			Median5minMinHR: med,
			SampleCount:     samples,
			Buckets5Min:     buckets,
			CoverageOK:      buckets >= MinBucketsPerHour,
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("HourlyHRSeriesForAwakeWindow iter %s: %v", date, err)
		return nil, false, err
	}

	// Zero-fill hours with no data so the returned slice matches the
	// awake-window length exactly. Caller can iterate without
	// special-casing gaps.
	slots := emitHourSlots(awakeStart, awakeEnd, loc)
	out := make([]HourlyHRStat, 0, len(slots))
	for _, slot := range slots {
		if got, ok := stats[slot]; ok {
			out = append(out, got)
			continue
		}
		out = append(out, HourlyHRStat{Hour: slot, CoverageOK: false})
	}
	return out, true, nil
}

// emitHourSlots returns the sequence of hour-boundary timestamps in
// [start, end), each in `loc`. start is rounded down to its hour;
// end is exclusive — an hour that begins exactly at end is NOT
// included. Pure function — unit-testable without DB.
func emitHourSlots(start, end time.Time, loc *time.Location) []time.Time {
	if loc == nil {
		loc = time.UTC
	}
	startH := start.In(loc).Truncate(time.Hour)
	out := []time.Time{}
	for t := startH; t.Before(end); t = t.Add(time.Hour) {
		out = append(out, t)
	}
	return out
}

// hourlyHRSeriesSQL is the per-hour estimator of one awake window [$1, $2):
// minute cell = median of the minute's samples, 5-minute bucket = median of its
// minute cells, hour = median of the bucket values; plus the number of covered
// buckets and the sample count. The minute cells keep a dense burst (many
// samples in one minute) from outweighing the other minutes of its bucket.
const hourlyHRSeriesSQL = `
		WITH ts_samples AS (
		    SELECT date::timestamptz AS ts, qty
		      FROM metric_points
		     WHERE metric_name = 'heart_rate'
		       AND quality = 'ok'
		       AND date >= $1
		       AND date <  $2
		),
		minute_cells AS (
		    SELECT date_trunc('minute', ts) AS minute,
		        percentile_cont(0.5) WITHIN GROUP (ORDER BY qty) AS minute_value,
		        COUNT(*) AS minute_samples
		      FROM ts_samples
		     GROUP BY 1
		),
		five_min AS (
		    SELECT
		        date_trunc('hour', minute) AS hour_bucket,
		        date_trunc('hour', minute)
		            + (FLOOR(EXTRACT(MINUTE FROM minute) / 5) * INTERVAL '5 minutes') AS bucket5,
		        percentile_cont(0.5) WITHIN GROUP (ORDER BY minute_value) AS bucket_value,
		        SUM(minute_samples) AS bucket_samples
		      FROM minute_cells
		     GROUP BY 1, 2
		)
		SELECT
		    hour_bucket,
		    percentile_cont(0.5) WITHIN GROUP (ORDER BY bucket_value) AS hour_value,
		    COUNT(*) AS buckets_5min,
		    SUM(bucket_samples)::INT AS sample_count
		  FROM five_min
		 GROUP BY hour_bucket
		 ORDER BY hour_bucket`
